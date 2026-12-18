import copy
import hashlib
import io
import json
import shutil
import subprocess
import wave
from pathlib import Path

import httpx
import numpy as np
import pytest
from PIL import Image

from karaoke_worker import manifest as mf
from karaoke_worker import package, pipeline, render, separated
from karaoke_worker.adapters import ffmpeg
from karaoke_worker.adapters.base import StageError
from karaoke_worker.api_client import ApiClient, ClientConfig, Job, LeaseLost, StorageError
from karaoke_worker.contracts import validate_contract
from karaoke_worker.domain import validate_score
from karaoke_worker.main import JobContext
from karaoke_worker.pipeline import Settings
from tests.score_fixtures import note, sample_score, track
from tests.test_fluidsynth import sf2_bytes

PROD = "e0af75c1-b57f-4a24-b2ff-a0f775aaf37f"
JOB_ID = "7d8fd0e4-86ca-46c2-92db-1a3708b1e99d"
REV = "8b2c7048-23ef-45aa-9767-efabf17fbf55"
SF_ID = "4b6f6c0e-2f9a-4f3e-9d55-2a1c7e0d9b11"
SF_BYTES = sf2_bytes()
SF_SHA = hashlib.sha256(SF_BYTES).hexdigest()
SF_KEY = f"soundfonts/{SF_ID}/{SF_SHA}.sf2"
SRC_BYTES = b"fake mp4 source"
SRC_SHA = hashlib.sha256(SRC_BYTES).hexdigest()
SRC_KEY = f"sources/{PROD}/{SRC_SHA}"
CONFIG = "c0" * 32
PREVIEW_HASH = "d1" * 32
SEPARATION_HASH = "12" * 32
STEM_BYTES = {name: f"RIFF {name} fixture".encode() for name in separated.STEM_NAMES}
FIVE_STEM_BYTES = {name: f"RIFF {name} fixture".encode() for name in separated.BASE_STEMS + separated.EXTRA_STEMS}
REAL_MIX_NO_VOCALS = separated.mix_no_vocals
VIS = {"schema_version": 1, "theme": "dark", "background": "#101828", "foreground": "#F4F4F5", "show_wave": True}
LYRICS = {"schema_version": 1, "duration_ms": 4000, "language": "ru", "lines": [
    {"id": "219f3c3b-99b0-4970-a1ed-315f1630bb6b", "text": "Привет <мир>", "start_ms": 0, "end_ms": 500, "confidence": 0.9,
     "words": [{"text": "Привет", "start_ms": 0, "end_ms": 500, "confidence": 0.9}]}]}


def sha(b):
    return hashlib.sha256(b).hexdigest()


class Api:
    def __init__(self):
        self.objects = {SF_KEY: SF_BYTES, SRC_KEY: SRC_BYTES}
        self.puts, self.gets, self.checkpoints = [], [], []
        self.revision = {"id": REV, "production_id": PROD, "score": sample_score(), "lyrics": copy.deepcopy(LYRICS),
                         "visualizer": dict(VIS)}

    def __call__(self, request):
        if request.url.host == "api.test":
            body = json.loads(request.content)
            if request.url.path == "/internal/v1/assets/sign":
                return httpx.Response(200, json={"method": body["operation"], "url": "http://minio.test/" + body["key"], "headers": {}})
            if request.url.path == f"/internal/v1/jobs/{JOB_ID}/revision":
                assert body == {"lease_token": "lease"}
                return httpx.Response(200, json=self.revision)
            if request.url.path.endswith("/checkpoint"):
                self.checkpoints.append(body)
                return httpx.Response(200, json={})
            return httpx.Response(404)
        key = request.url.path.lstrip("/")
        if request.method == "PUT":
            self.puts.append(key)
            self.objects[key] = request.read()
            return httpx.Response(200)
        self.gets.append(key)
        if key not in self.objects:
            return httpx.Response(404)
        return httpx.Response(200, content=self.objects[key])


@pytest.fixture
def api():
    return Api()


@pytest.fixture
def client(api):
    c = ApiClient(ClientConfig(api_base="http://api.test", worker_token="t" * 40, worker_id="w", connect_retries=0),
                  transport=httpx.MockTransport(api), sleep=lambda s: None)
    yield c
    c.close()


@pytest.fixture
def settings(tmp_path):
    root = tmp_path / "ws"
    root.mkdir()
    return Settings(workspace_root=root)


SOUNDFONT = {"id": SF_ID, "version": "3.1", "sha256": SF_SHA, "storage_key": SF_KEY}


def package_job(**over):
    inp = {"package_id": JOB_ID, "revision_id": REV, "render_config_hash": CONFIG, "renderer_version": "karaoke-render-1",
           "source_key": SRC_KEY, "source": {"key": SRC_KEY, "sha256": SRC_SHA, "media_kind": "audio", "duration_ms": 4000},
           "soundfont": dict(SOUNDFONT), "production": {"title": "Песня", "artist": "Артист", "language": "ru", "duration_ms": 4000},
           "cover": None, "allow_empty_score": False, "model_versions": {"basic_pitch": "0.4.0"}}
    inp.update(over)
    return Job(id=JOB_ID, kind="render_package", production_id=PROD, revision_id=REV, input_hash=CONFIG, input=inp,
               parameters={}, attempt=1, lease_token="lease")


def preview_job(start=500, end=2500):
    inp = {"revision_id": REV, "soundfont": dict(SOUNDFONT), "start_ms": start, "end_ms": end, "renderer_version": "karaoke-render-1"}
    return Job(id=JOB_ID, kind="render_preview", production_id=PROD, revision_id=REV, input_hash=PREVIEW_HASH, input=inp,
               parameters={}, attempt=1, lease_token="lease")


def separated_preview_job(api, start=1000, end=2500, stem_bytes=None, demucs_model="htdemucs"):
    stem_bytes = STEM_BYTES if stem_bytes is None else stem_bytes
    order = separated.stem_set(stem_bytes)
    assert order is not None
    stems = {}
    for name in order:
        content = stem_bytes[name]
        key = f"productions/{PROD}/working/separate/{SEPARATION_HASH}/{name}.wav"
        api.objects[key] = content
        stems[name] = {
            "kind": f"stem_{name}",
            "storage_key": key,
            "mime": "audio/wav",
            "size_bytes": len(content),
            "sha256": sha(content),
        }
    inp = {
        "revision_id": REV,
        "start_ms": start,
        "end_ms": end,
        "renderer_version": "karaoke-separated-render-1",
        "accompaniment_mode": "demucs_no_vocals",
        "source_sha256": SRC_SHA,
        "demucs_model": demucs_model,
        "mix_version": separated.MIX_VERSION,
        "stems": stems,
    }
    return Job(id=JOB_ID, kind="render_preview", production_id=PROD, revision_id=REV, input_hash=PREVIEW_HASH, input=inp,
               parameters={}, attempt=1, lease_token="lease")


def separated_package_job(api, *, stem_bytes=None, job_revision=REV, **over):
    stem_bytes = STEM_BYTES if stem_bytes is None else stem_bytes
    order = separated.stem_set(stem_bytes)
    assert order is not None
    stems = {}
    for name in order:
        content = stem_bytes[name]
        key = f"productions/{PROD}/working/separate/{SEPARATION_HASH}/{name}.wav"
        api.objects[key] = content
        stems[name] = {
            "kind": f"stem_{name}",
            "storage_key": key,
            "mime": "audio/wav",
            "size_bytes": len(content),
            "sha256": sha(content),
        }
    inp = {
        "package_id": JOB_ID,
        "revision_id": job_revision,
        "render_config_hash": CONFIG,
        "renderer_version": "karaoke-separated-render-1",
        "source_key": SRC_KEY,
        "source": {"key": SRC_KEY, "sha256": SRC_SHA, "media_kind": "audio", "duration_ms": 4000},
        "production": {"title": "Песня", "artist": "Артист", "language": "ru", "duration_ms": 4000},
        "cover": None,
        "allow_empty_score": False,
        "accompaniment_mode": "demucs_no_vocals",
        "source_sha256": SRC_SHA,
        "demucs_model": "htdemucs",
        "mix_version": separated.MIX_VERSION,
        "stems": stems,
    }
    inp.update(over)
    return Job(id=JOB_ID, kind="render_package", production_id=PROD, revision_id=job_revision,
               input_hash=CONFIG, input=inp, parameters={}, attempt=1, lease_token="lease")


def forbid_separated_package_synth_and_demucs(monkeypatch):
    def forbidden(*args, **kwargs):
        pytest.fail("separated package invoked a forbidden synth, SoundFont, audible-score, or Demucs operation")

    for target in (
        "karaoke_worker.render.renderer_versions",
        "karaoke_worker.render._Render.soundfont",
        "karaoke_worker.package.render_accompaniment",
        "karaoke_worker.package.audible_note_count",
        "karaoke_worker.adapters.fluidsynth.version",
        "karaoke_worker.adapters.fluidsynth.render",
        "karaoke_worker.adapters.demucs.separate",
    ):
        monkeypatch.setattr(target, forbidden)


def forbid_synth_revision_source_and_demucs(monkeypatch):
    def forbidden(*args, **kwargs):
        pytest.fail("separated preview invoked a forbidden synth, revision, or Demucs operation")

    for target in (
        "karaoke_worker.render.renderer_versions",
        "karaoke_worker.render._Render.revision",
        "karaoke_worker.render._Render.soundfont",
        "karaoke_worker.package.clip_score",
        "karaoke_worker.package.render_accompaniment",
        "karaoke_worker.adapters.fluidsynth.version",
        "karaoke_worker.adapters.fluidsynth.render",
        "karaoke_worker.adapters.demucs.separate",
    ):
        monkeypatch.setattr(target, forbidden)


class Media:
    """Stands in for FluidSynth/FFmpeg at the module boundaries; records calls."""

    def __init__(self):
        self.renders, self.mixes, self.commands = [], [], []
        self.audio_inputs = []
        self.covers = []
        self.overlays, self.frames = [], []
        self.originals, self.waves = [], []
        self.source_video = {"index": 0, "codec_type": "video", "codec_name": "h264", "pix_fmt": "yuv420p", "width": 1280,
                             "height": 720, "avg_frame_rate": "30/1"}
        self.source_streams = None

    def render(self, score, soundfont, workdir, *, duration_ms, timeout, cancel_event):
        assert Path(soundfont).read_bytes() == SF_BYTES
        self.renders.append((copy.deepcopy(score), duration_ms))
        Path(workdir).mkdir(parents=True, exist_ok=True)
        out = Path(workdir) / "accompaniment.wav"
        out.write_bytes(b"RIFF synthesized")
        return out

    def mix(self, stems, workdir, *, start_ms, duration_ms, timeout, cancel_event):
        self.mixes.append({
            "names": tuple(stems),
            "contents": {name: Path(path).read_bytes() for name, path in stems.items()},
            "start_ms": start_ms,
            "duration_ms": duration_ms,
            "timeout": timeout,
            "cancel_event": cancel_event,
        })
        Path(workdir).mkdir(parents=True, exist_ok=True)
        out = Path(workdir) / "accompaniment.wav"
        out.write_bytes(b"RIFF separated")
        self.mixes[-1]["path"] = out
        return out

    def encode_audio(self, wav, flac, m4a, *, timeout, cancel_event):
        self.audio_inputs.append((str(wav), Path(wav).read_bytes()))
        Path(flac).write_bytes(b"fLaC synthesized")
        Path(m4a).write_bytes(b"m4a synthesized")

    def encode_aac(self, wav, m4a, *, timeout, cancel_event):
        Path(m4a).write_bytes(b"m4a original" if Path(m4a).name == "original.m4a" else b"m4a preview")

    def decode_original(self, source, out, *, duration_ms, timeout, cancel_event):
        self.originals.append((Path(source).read_bytes(), duration_ms))
        Path(out).parent.mkdir(parents=True, exist_ok=True)
        Path(out).write_bytes(b"RIFF original")
        return Path(out)

    def write_waves(self, accompaniment, original, out, *, duration_ms, color):
        self.waves.append({"acc": Path(accompaniment).read_bytes(),
                           "orig": original and Path(original).read_bytes(),
                           "duration_ms": duration_ms, "color": color})
        Path(out).parent.mkdir(parents=True, exist_ok=True)
        Path(out).write_bytes(b'{"version":1}')
        return Path(out)

    def cover(self, wav, out, *, visualizer, title, artist, font_dir):
        self.covers.append({"wav": Path(wav).name, "colors": (visualizer["background"], visualizer["foreground"]),
                            "title": title, "artist": artist, "font_dir": font_dir})
        Path(out).write_bytes(b"generated cover")
        return Path(out)

    def overlay_cover(self, image, wav, out, *, visualizer, title, artist, credit, font_dir):
        self.overlays.append({"image": Path(image).read_bytes(), "wav": Path(wav).name, "title": title, "artist": artist,
                              "credit": credit, "font_dir": font_dir})
        Path(out).write_bytes(b"overlay cover")
        return Path(out)

    def frame(self, image, out, *, visualizer, credit, font_dir):
        self.frames.append({"image": Path(image).read_bytes(), "out": Path(out), "credit": credit, "font_dir": font_dir})
        Path(out).write_bytes(b"frame background")
        return Path(out)

    def run(self, command, timeout, cancel_event=None, **kw):
        self.commands.append(list(command))
        Path(command[-1]).write_bytes(b"media:" + Path(command[-1]).name.encode())
        import subprocess
        return subprocess.CompletedProcess(command, 0, b"", b"")

    def probe(self, path, *, timeout, cancel_event):
        name = Path(path).name
        ms = self.renders[-1][1] if self.renders else self.mixes[-1]["duration_ms"] if self.mixes else 4000
        dur = f"{ms / 1000:.3f}"
        if name == "final.mp4":
            return {"streams": [dict(self.source_video, duration=dur), {"codec_type": "audio", "codec_name": "aac", "duration": dur}], "format": {}}
        if name.endswith(".flac"):
            return {"streams": [{"codec_type": "audio", "codec_name": "flac", "duration": dur}], "format": {}}
        if name.endswith(".m4a"):
            return {"streams": [{"codec_type": "audio", "codec_name": "aac", "duration": dur}], "format": {}}
        return {"streams": self.source_streams or [self.source_video, {"index": 1, "codec_type": "audio", "codec_name": "mp3"}],
                "format": {}}


@pytest.fixture
def media(monkeypatch):
    m = Media()
    monkeypatch.setattr("karaoke_worker.package.render_accompaniment", m.render)
    monkeypatch.setattr("karaoke_worker.package.encode_audio", m.encode_audio)
    monkeypatch.setattr("karaoke_worker.package.encode_aac", m.encode_aac)
    monkeypatch.setattr("karaoke_worker.separated.mix_no_vocals", m.mix)
    monkeypatch.setattr("karaoke_worker.cover.render_cover", m.cover)
    monkeypatch.setattr("karaoke_worker.cover.render_overlay_cover", m.overlay_cover)
    monkeypatch.setattr("karaoke_worker.cover.frame_background", m.frame)
    monkeypatch.setattr("karaoke_worker.original.decode_wav", m.decode_original)
    monkeypatch.setattr("karaoke_worker.waves.write_waves", m.write_waves)
    monkeypatch.setattr("karaoke_worker.render.run_bounded", m.run)
    monkeypatch.setattr("karaoke_worker.adapters.ffmpeg.probe", m.probe)
    monkeypatch.setattr("karaoke_worker.adapters.fluidsynth.version", lambda *a, **k: "2.3.1")
    monkeypatch.setattr("karaoke_worker.adapters.video.ffmpeg_version", lambda *a, **k: "6.1.1")
    return m


def run(kind, job, client, settings):
    handler = pipeline.make_handlers(settings, transcriber=object())[kind]
    ctx = JobContext(job=job, client=client)
    return handler(ctx)


PREFIX = f"productions/{PROD}/working/render_package/{JOB_ID}/"  # staging: the API copies to packages/


AUDIO_SOURCE_STREAMS = [{"index": 0, "codec_type": "audio", "codec_name": "mp3"}]
OPTIONAL_FILES = ["audio/original.m4a", "visualizer/waves.json"]
VIDEO_SOURCE = {"key": SRC_KEY, "sha256": SRC_SHA, "media_kind": "video", "duration_ms": 4000}


def test_render_package_uploads_package_files_then_manifest_last(api, client, settings, media):
    media.source_streams = AUDIO_SOURCE_STREAMS
    result = run("render_package", package_job(), client, settings)
    assert api.puts[-1] == PREFIX + "manifest.json"
    assert sorted(api.puts[:-1]) == sorted(PREFIX + p for p in list(mf.PACKAGE_FILES) + OPTIONAL_FILES)
    manifest = json.loads(api.objects[PREFIX + "manifest.json"].decode("utf-8"))
    validate_contract("manifest", manifest)
    assert manifest["package_id"] == JOB_ID and manifest["revision_id"] == REV
    assert (manifest["title"], manifest["artist"], manifest["language"], manifest["duration_ms"]) == ("Песня", "Артист", "ru", 4000)
    assert manifest["soundfont"] == {"id": SF_ID, "version": "3.1", "sha256": SF_SHA}
    rv = manifest["renderer_versions"]
    assert rv["fluidsynth"] == "2.3.1" and rv["ffmpeg"] == "6.1.1" and rv["worker_format"] == "1"
    assert rv["renderer"] == "karaoke-render-1" and rv["model_basic_pitch"] == "0.4.0"
    for f in manifest["files"]:
        data = api.objects[PREFIX + f["path"]]
        assert (f["size_bytes"], f["sha256"]) == (len(data), sha(data))
    assert json.loads(api.objects[PREFIX + "lyrics/words.json"].decode("utf-8")) == LYRICS
    assert json.loads(api.objects[PREFIX + "visualizer.json"]) == VIS
    vtt = api.objects[PREFIX + "lyrics/cues.vtt"].decode("utf-8")
    assert vtt.startswith("WEBVTT") and "Привет &lt;мир&gt;" in vtt
    out = result.output
    assert out["package_id"] == JOB_ID and out["render_config_hash"] == CONFIG and out["duration_ms"] == 4000
    assert out["manifest"]["storage_key"] == PREFIX + "manifest.json"
    assert out["manifest"]["sha256"] == sha(api.objects[PREFIX + "manifest.json"])
    assert result.assets == []  # the API records package assets itself after verifying them
    # audio source: the source is downloaded once for the original track; the visualizer maps only the synthesized audio
    assert api.gets.count(SRC_KEY) == 1
    vis_cmd = next(c for c in media.commands if c[-1].endswith("final.mp4"))
    assert "showwaves" not in " ".join(vis_cmd)
    assert [vis_cmd[i + 1] for i, a in enumerate(vis_cmd) if a == "-map"] == ["[v]", "2:a:0"]
    assert api.objects[PREFIX + "audio/original.m4a"] == b"m4a original"
    assert media.originals == [(SRC_BYTES, 4000)]
    assert media.waves == [{"acc": b"RIFF synthesized", "orig": b"RIFF original", "duration_ms": 4000,
                            "color": VIS["foreground"]}]
    paths = [f["path"] for f in manifest["files"]]
    assert "audio/original.m4a" in paths and "visualizer/waves.json" in paths
    # the full, exact revision score was rendered at the production duration
    assert media.renders == [(sample_score(), 4000)]


def test_render_package_without_show_wave_has_no_waves_file(api, client, settings, media):
    media.source_streams = AUDIO_SOURCE_STREAMS
    api.revision["visualizer"] = dict(VIS, show_wave=False)
    run("render_package", package_job(), client, settings)
    assert PREFIX + "visualizer/waves.json" not in api.puts and media.waves == []
    assert PREFIX + "audio/original.m4a" in api.puts


def test_render_package_video_source_has_original_but_no_waves(api, client, settings, media):
    run("render_package", package_job(source=dict(VIDEO_SOURCE)), client, settings)
    assert api.gets.count(SRC_KEY) == 1
    assert PREFIX + "audio/original.m4a" in api.puts
    assert PREFIX + "visualizer/waves.json" not in api.puts and media.waves == []


def test_render_package_source_without_audio_has_no_original(api, client, settings, media):
    media.source_streams = [media.source_video]
    run("render_package", package_job(source=dict(VIDEO_SOURCE)), client, settings)
    assert PREFIX + "audio/original.m4a" not in api.puts and media.originals == []


def test_render_package_audio_source_without_audio_draws_waves_without_original(api, client, settings, media):
    # A cover-art-only probe: no audio, and the attached picture is not a video picture.
    media.source_streams = [dict(media.source_video, disposition={"attached_pic": 1})]
    run("render_package", package_job(), client, settings)
    assert PREFIX + "audio/original.m4a" not in api.puts
    assert [w["orig"] for w in media.waves] == [None]
    assert PREFIX + "visualizer/waves.json" in api.puts


def test_render_preview_never_downloads_the_source(api, client, settings, media):
    run("render_preview", preview_job(), client, settings)
    assert SRC_KEY not in api.gets and media.originals == [] and media.waves == []


def test_package_without_cover_asset_draws_the_generated_cover_from_the_mix(api, client, settings, media):
    run("render_package", package_job(), client, settings)
    assert media.covers == [{"wav": "accompaniment.wav", "colors": (VIS["background"], VIS["foreground"]),
                             "title": "Песня", "artist": "Артист", "font_dir": settings.cover_font_dir}]
    assert not any(c[-1].endswith("cover.jpg") for c in media.commands)  # no FFmpeg placeholder
    assert api.objects[PREFIX + "cover.jpg"] == b"generated cover"


COVER_BYTES = b"found cover image bytes"
COVER_KEY = f"productions/{PROD}/covers/{sha(COVER_BYTES)}"


def cover_job(api, **cover_over):
    api.objects[COVER_KEY] = COVER_BYTES
    asset = {"storage_key": COVER_KEY, "mime": "image/jpeg", "size_bytes": len(COVER_BYTES), "sha256": sha(COVER_BYTES)}
    asset.update(cover_over)
    return package_job(cover={k: v for k, v in asset.items() if v is not None})


def visualizer_cmd(media):
    return next(c for c in media.commands if c[-1].endswith("final.mp4"))


def test_overlay_cover_draws_the_found_image_and_the_blurred_frame(api, client, settings, media):
    run("render_package", cover_job(api, style="overlay", credit="Ann · CC BY 2.0"), client, settings)
    assert media.covers == []
    assert media.overlays == [{"image": COVER_BYTES, "wav": "accompaniment.wav", "title": "Песня", "artist": "Артист",
                               "credit": "Ann · CC BY 2.0", "font_dir": settings.cover_font_dir}]
    assert [(f["image"], f["out"].name, f["credit"], f["font_dir"]) for f in media.frames] == [
        (COVER_BYTES, "frame.png", "Ann · CC BY 2.0", settings.cover_font_dir)]
    assert not any(c[-1].endswith("cover.jpg") for c in media.commands)  # no FFmpeg letterbox
    assert api.objects[PREFIX + "cover.jpg"] == b"overlay cover"
    cmd = visualizer_cmd(media)
    inputs = [cmd[i + 1] for i, a in enumerate(cmd) if a == "-i"]
    assert inputs[0] == str(media.frames[0]["out"]) and "color=c=" not in " ".join(cmd)


def test_overlay_cover_without_credit_passes_an_empty_credit(api, client, settings, media):
    run("render_package", cover_job(api, style="overlay"), client, settings)
    assert media.overlays[0]["credit"] == "" and media.frames[0]["credit"] == ""


@pytest.mark.parametrize("style", ["image", None])
def test_image_style_and_old_jobs_letterbox_the_cover_without_background(api, client, settings, media, style):
    run("render_package", cover_job(api, style=style, credit="" if style else None), client, settings)
    assert media.covers == [] and media.overlays == [] and media.frames == []
    letterbox = [c for c in media.commands if c[-1].endswith("cover.jpg")]
    assert len(letterbox) == 1 and "pad=" in " ".join(letterbox[0])
    assert "color=c=0x101828" in " ".join(visualizer_cmd(media))


def test_overlay_frame_is_written_outside_the_package_folder(api, client, settings, media):
    run("render_package", cover_job(api, style="overlay"), client, settings)
    frame_path = media.frames[0]["out"]
    assert frame_path.name == "frame.png" and "package" not in frame_path.parts
    assert not any(p.endswith("frame.png") for p in api.puts)


@pytest.mark.parametrize("credit", [None, 7, ["Ann"]])
def test_non_string_cover_credit_is_invalid_input(api, client, settings, media, credit):
    job = cover_job(api, style="overlay")
    job.input["cover"]["credit"] = credit
    with pytest.raises(StageError) as err:
        run("render_package", job, client, settings)
    assert err.value.code == "invalid_input" and media.overlays == [] and api.puts == []


def test_unknown_cover_style_is_invalid_input(api, client, settings, media):
    with pytest.raises(StageError) as err:
        run("render_package", cover_job(api, style="zzz"), client, settings)
    assert err.value.code == "invalid_input" and not err.value.retryable
    assert media.overlays == [] and api.puts == []


def test_video_source_ignores_the_overlay_frame(api, client, settings, media):
    job = cover_job(api, style="overlay")
    job.input["source"] = {"key": SRC_KEY, "sha256": SRC_SHA, "media_kind": "video", "duration_ms": 4000}
    run("render_package", job, client, settings)
    cmd = visualizer_cmd(media)
    assert [cmd[i + 1] for i, a in enumerate(cmd) if a == "-map"] == ["0:0", "1:a:0"]
    assert str(media.frames[0]["out"]) not in cmd


def test_video_source_copies_compatible_video_with_new_audio_only(api, client, settings, media):
    job = package_job(source={"key": SRC_KEY, "sha256": SRC_SHA, "media_kind": "video", "duration_ms": 4000})
    run("render_package", job, client, settings)
    assert SRC_KEY in api.gets
    cmd = next(c for c in media.commands if c[-1].endswith("final.mp4"))
    assert [cmd[i + 1] for i, a in enumerate(cmd) if a == "-map"] == ["0:0", "1:a:0"]
    assert cmd[cmd.index("-c:v") + 1] == "copy"


def test_video_source_with_cover_art_first_maps_the_real_picture(api, client, settings, media):
    media.source_streams = [
        {"index": 0, "codec_type": "video", "codec_name": "png", "width": 48, "height": 48, "disposition": {"attached_pic": 1}},
        {"index": 1, "codec_type": "audio", "codec_name": "aac"},
        dict(media.source_video, index=2),
    ]
    job = package_job(source={"key": SRC_KEY, "sha256": SRC_SHA, "media_kind": "video", "duration_ms": 4000})
    run("render_package", job, client, settings)
    cmd = next(c for c in media.commands if c[-1].endswith("final.mp4"))
    assert [cmd[i + 1] for i, a in enumerate(cmd) if a == "-map"] == ["0:2", "1:a:0"]


def test_video_source_incompatible_codec_is_transcoded(api, client, settings, media, monkeypatch):
    media.source_video = dict(media.source_video, codec_name="hevc")
    job = package_job(source={"key": SRC_KEY, "sha256": SRC_SHA, "media_kind": "video", "duration_ms": 4000})
    # The probe of the final file reports the same stream; make it compatible for the output check.
    original_probe = media.probe

    def probe(path, **kw):
        body = original_probe(path, **kw)
        if Path(path).name == "final.mp4":
            body["streams"][0]["codec_name"] = "h264"
        return body
    monkeypatch.setattr("karaoke_worker.adapters.ffmpeg.probe", probe)
    run("render_package", job, client, settings)
    cmd = next(c for c in media.commands if c[-1].endswith("final.mp4"))
    assert cmd[cmd.index("-c:v") + 1] == "libx264"


def test_corrupt_source_fails_integrity(api, client, settings, media):
    api.objects[SRC_KEY] = b"tampered"
    job = package_job(source={"key": SRC_KEY, "sha256": SRC_SHA, "media_kind": "video", "duration_ms": 4000})
    with pytest.raises(StageError) as err:
        run("render_package", job, client, settings)
    assert err.value.code == "input_integrity"


def test_zero_audible_notes_needs_explicit_allow(api, client, settings, media):
    for t in api.revision["score"]["tracks"]:
        t["notes"] = []
    with pytest.raises(StageError) as err:
        run("render_package", package_job(), client, settings)
    assert err.value.code == "empty_score" and not err.value.retryable
    assert api.puts == []
    run("render_package", package_job(allow_empty_score=True), client, settings)
    assert api.puts[-1] == PREFIX + "manifest.json"


def test_soundfont_hash_mismatch_is_not_retryable(api, client, settings, media):
    api.objects[SF_KEY] = b"RIFF other bytes"
    with pytest.raises(StageError) as err:
        run("render_package", package_job(), client, settings)
    assert err.value.code == "input_integrity" and not err.value.retryable
    assert api.puts == []


def test_missing_soundfont_object_is_not_retryable(api, client, settings, media):
    del api.objects[SF_KEY]
    with pytest.raises(StorageError) as err:
        run("render_preview", preview_job(), client, settings)
    assert err.value.code == "storage_not_found" and not err.value.retryable


def test_revision_must_be_the_jobs_exact_revision(api, client, settings, media):
    api.revision["id"] = "9b2c7048-23ef-45aa-9767-efabf17fbf55"
    with pytest.raises(StageError) as err:
        run("render_package", package_job(), client, settings)
    assert err.value.code == "invalid_input"


@pytest.mark.parametrize("kind", ["render_preview", "render_package"])
def test_stored_duplicate_unmuted_channels_fail_with_actionable_invalid_input(kind, api, client, settings, media):
    vocals = api.revision["score"]["tracks"][3]
    vocals["channel"] = 0
    vocals["muted"] = False
    job = preview_job() if kind == "render_preview" else package_job()

    with pytest.raises(StageError) as error:
        run(kind, job, client, settings)

    assert (error.value.code, error.value.retryable) == ("invalid_input", False)
    assert "$.tracks[3].channel" in error.value.message
    assert "Unmuted tracks with duplicate MIDI channels cannot be exported safely" in error.value.message
    assert api.puts == []


@pytest.mark.parametrize("kind", ["render_preview", "render_package"])
def test_stored_sub_tick_collision_fails_with_actionable_invalid_input(kind, api, client, settings, media):
    score = api.revision["score"]
    score["tempos"] = [{"time_ms": 0, "bpm": 20.7}]
    score["tracks"] = [track("Lead", [note("tick-a", 60, 624, 1), note("tick-b", 60, 625, 1)])]
    job = preview_job() if kind == "render_preview" else package_job()

    with pytest.raises(StageError) as error:
        run(kind, job, client, settings)

    assert (error.value.code, error.value.retryable) == ("invalid_input", False)
    assert "$.tracks[0].notes[1].start_ms" in error.value.message
    assert "Same-pitch overlapping notes cannot be exported unambiguously to MIDI" in error.value.message
    assert api.puts == []


def test_package_score_midi_value_error_is_structured_invalid_input(api, client, settings, media, monkeypatch):
    message = "Same-pitch overlapping notes cannot be exported unambiguously to MIDI"

    def reject(score):
        raise ValueError(message)

    monkeypatch.setattr("karaoke_worker.render.score_to_midi_bytes", reject)
    with pytest.raises(StageError) as error:
        run("render_package", package_job(), client, settings)

    assert (error.value.code, error.value.retryable, error.value.message) == ("invalid_input", False, message)


def test_preview_clip_tick_collision_is_structured_invalid_input(api, client, settings, media):
    score = api.revision["score"]
    score["tempos"] = [{"time_ms": 0, "bpm": 60.0}]
    score["tracks"] = [track("Lead", [note("clip-a", 60, 0, 101), note("clip-b", 60, 101, 1)])]
    validate_score(score)  # The full revision touches at tick 48 and is valid.

    with pytest.raises(StageError) as error:
        run("render_preview", preview_job(100, 1000), client, settings)

    assert (error.value.code, error.value.retryable) == ("invalid_input", False)
    assert "$.tracks[0].notes[1].start_ms" in error.value.message
    assert "Same-pitch overlapping notes cannot be exported unambiguously to MIDI" in error.value.message
    assert media.renders == [] and api.puts == []


def test_score_duration_must_match_production(api, client, settings, media):
    job = package_job(production={"title": "T", "artist": "", "language": "ru", "duration_ms": 5000})
    with pytest.raises(StageError) as err:
        run("render_package", job, client, settings)
    assert err.value.code == "invalid_input"


@pytest.mark.parametrize("field", ["package_id", "render_config_hash"])
def test_package_input_must_match_job(api, client, settings, media, field):
    with pytest.raises(StageError) as err:
        run("render_package", package_job(**{field: "x"}), client, settings)
    assert err.value.code == "invalid_input"


def test_render_preview_clips_range_and_uploads_working_preview(api, client, settings, media):
    saved = copy.deepcopy(api.revision["score"])
    result = run("render_preview", preview_job(500, 2500), client, settings)
    key = f"productions/{PROD}/working/render_preview/{PREVIEW_HASH}/preview.m4a"
    assert api.puts == [key]
    rendered, duration = media.renders[0]
    assert duration == 2000 and rendered["duration_ms"] == 2000
    assert rendered["tempos"] == [{"time_ms": 0, "bpm": 120.0}, {"time_ms": 1500, "bpm": 60.0}]
    assert api.revision["score"] == saved
    out = result.output
    assert out["preview"]["storage_key"] == key and out["preview"]["kind"] == "preview" and out["preview"]["mime"] == "audio/mp4"
    assert (out["start_ms"], out["end_ms"], out["duration_ms"], out["revision_id"]) == (500, 2500, 2000, REV)
    assert out["soundfont"] == {"id": SF_ID, "version": "3.1", "sha256": SF_SHA}
    assert out["renderer_versions"]["fluidsynth"] == "2.3.1"
    assert result.assets == [out["preview"]]


@pytest.mark.parametrize("start,end", [(0, 30_001), (3000, 2000), (0, 4001)])
def test_render_preview_rejects_bad_ranges(api, client, settings, media, start, end):
    with pytest.raises(StageError) as err:
        run("render_preview", preview_job(start, end), client, settings)
    assert err.value.code == "invalid_input"


def test_separated_preview_downloads_exact_stems_and_bypasses_synth_score_source_and_demucs(
    api, client, settings, media, monkeypatch
):
    job = separated_preview_job(api)
    forbid_synth_revision_source_and_demucs(monkeypatch)
    downloads = []
    original_download = render._Render.download_verified

    def record_download(renderer, key, sha256, dest, what, *, expected_size=None):
        downloads.append((key, sha256, expected_size, Path(dest).name))
        return original_download(renderer, key, sha256, dest, what, expected_size=expected_size)

    monkeypatch.setattr(render._Render, "download_verified", record_download)
    result = run("render_preview", job, client, settings)

    expected_downloads = [
        (job.input["stems"][name]["storage_key"], job.input["stems"][name]["sha256"],
         job.input["stems"][name]["size_bytes"], f"{name}.wav")
        for name in separated.STEM_NAMES
    ]
    assert downloads == expected_downloads
    assert api.gets == [call[0] for call in expected_downloads]
    assert SF_KEY not in api.gets and SRC_KEY not in api.gets
    assert media.renders == []
    assert len(media.mixes) == 1
    mixed = media.mixes[0]
    assert mixed["names"] == separated.STEM_NAMES
    assert mixed["contents"] == STEM_BYTES
    assert (mixed["start_ms"], mixed["duration_ms"], mixed["timeout"]) == (1000, 1500, settings.ffmpeg_timeout)

    key = f"productions/{PROD}/working/render_preview/{PREVIEW_HASH}/preview.m4a"
    assert api.puts == [key]
    out = result.output
    assert out["preview"]["storage_key"] == key
    assert (out["revision_id"], out["start_ms"], out["end_ms"], out["duration_ms"]) == (REV, 1000, 2500, 1500)
    assert out["accompaniment_mode"] == "demucs_no_vocals"
    assert out["mix_version"] == separated.MIX_VERSION
    assert "soundfont" not in out
    assert out["renderer_versions"]["worker_format"] == "2"
    assert out["renderer_versions"]["mix"] == separated.MIX_VERSION
    assert out["renderer_versions"]["renderer"] == "karaoke-separated-render-1"
    assert "fluidsynth" not in out["renderer_versions"]
    assert result.assets == [out["preview"]]
    assert list(settings.workspace_root.iterdir()) == []


def test_separated_renderer_provenance_does_not_call_fluidsynth(monkeypatch):
    job = separated_preview_job(Api())
    spec = separated.parse_separated_input(job.input, production_id=PROD)
    monkeypatch.setattr("karaoke_worker.adapters.video.ffmpeg_version", lambda: "6.1.1")
    monkeypatch.setattr("karaoke_worker.adapters.fluidsynth.version", lambda: pytest.fail("FluidSynth must not be called"))
    monkeypatch.setattr(render, "worker_version", lambda: "9.9.9")

    assert render.separated_renderer_versions(job.input, spec) == {
        "ffmpeg": "6.1.1",
        "worker_format": "2",
        "worker": "9.9.9",
        "mix": separated.MIX_VERSION,
        "renderer": "karaoke-separated-render-1",
    }


@pytest.mark.parametrize("failure", ["size", "hash", "mix", "probe"])
def test_separated_preview_failures_have_no_fallback_or_upload(api, client, settings, media, monkeypatch, failure):
    job = separated_preview_job(api)
    forbid_synth_revision_source_and_demucs(monkeypatch)
    drums_key = job.input["stems"]["drums"]["storage_key"]
    expected_code = "input_integrity"
    if failure == "size":
        api.objects[drums_key] += b"unexpected"
    elif failure == "hash":
        corrupted = bytearray(api.objects[drums_key])
        corrupted[0] ^= 1
        api.objects[drums_key] = bytes(corrupted)
    elif failure == "mix":
        expected_code = "invalid_output"

        def fail_mix(*args, **kwargs):
            raise StageError("invalid_output", "mix failed", False)

        monkeypatch.setattr(separated, "mix_no_vocals", fail_mix)
    else:
        expected_code = "invalid_probe"

        def fail_probe(*args, **kwargs):
            raise StageError("invalid_probe", "probe failed", False)

        monkeypatch.setattr(ffmpeg, "probe", fail_probe)

    with pytest.raises(StageError) as error:
        run("render_preview", job, client, settings)

    assert (error.value.code, error.value.retryable) == (expected_code, False)
    assert api.puts == []
    assert media.renders == []
    assert SRC_KEY not in api.gets and SF_KEY not in api.gets
    assert list(settings.workspace_root.iterdir()) == []


def test_unknown_accompaniment_mode_is_invalid_input(api, client, settings, media):
    job = preview_job()
    job.input["accompaniment_mode"] = "unknown"
    with pytest.raises(StageError) as error:
        run("render_preview", job, client, settings)
    assert (error.value.code, error.value.retryable) == ("invalid_input", False)
    assert api.gets == [] and api.puts == [] and media.renders == [] and media.mixes == []


@pytest.mark.parametrize("revision_id", [None, "9b2c7048-23ef-45aa-9767-efabf17fbf55"])
def test_separated_preview_requires_matching_job_revision_before_storage(
    api, client, settings, media, monkeypatch, revision_id
):
    job = separated_preview_job(api)
    if revision_id is None:
        job.input.pop("revision_id")
    else:
        job.input["revision_id"] = revision_id
    forbid_synth_revision_source_and_demucs(monkeypatch)

    with pytest.raises(StageError) as error:
        run("render_preview", job, client, settings)

    assert (error.value.code, error.value.retryable) == ("invalid_input", False)
    assert api.gets == [] and api.puts == [] and api.checkpoints == []
    assert media.renders == [] and media.mixes == []


def test_separated_package_empty_score_exports_all_files_without_synth_or_source_audio(
    api, client, settings, media, monkeypatch
):
    api.revision["score"]["tracks"] = []
    job = separated_package_job(api)
    forbid_separated_package_synth_and_demucs(monkeypatch)

    result = run("render_package", job, client, settings)

    # the stems, then the source once for the original track; never the SoundFont
    expected_downloads = [job.input["stems"][name]["storage_key"] for name in separated.STEM_NAMES] + [SRC_KEY]
    assert api.gets == expected_downloads
    assert SF_KEY not in api.gets
    assert api.puts[-1] == PREFIX + "manifest.json"
    assert sorted(api.puts[:-1]) == sorted(PREFIX + path for path in list(mf.PACKAGE_FILES) + OPTIONAL_FILES)
    assert all(key.startswith(PREFIX) for key in api.puts)
    manifest = json.loads(api.objects[PREFIX + "manifest.json"])
    validate_contract("manifest_v2", manifest)
    assert manifest["format_version"] == 2 and manifest["revision_id"] == REV
    assert manifest["accompaniment"] == {
        "mode": "demucs_no_vocals",
        "demucs_model": "htdemucs",
        "mix_version": separated.MIX_VERSION,
        "stems": {
            name: {"sha256": job.input["stems"][name]["sha256"], "size_bytes": len(STEM_BYTES[name])}
            for name in separated.STEM_NAMES
        },
    }
    serialized_accompaniment = json.dumps(manifest["accompaniment"])
    assert "storage_key" not in serialized_accompaniment
    assert '"kind"' not in serialized_accompaniment and '"mime"' not in serialized_accompaniment
    assert "soundfont" not in manifest and "vocals" not in manifest["accompaniment"]["stems"]
    assert "fluidsynth" not in manifest["renderer_versions"]
    assert manifest["renderer_versions"]["worker_format"] == "2"
    assert manifest["renderer_versions"]["mix"] == separated.MIX_VERSION

    assert api.objects[PREFIX + "score/score.mid"].startswith(b"MThd")
    assert b"<score-partwise" in api.objects[PREFIX + "score/score.musicxml"]
    assert api.objects[PREFIX + "lyrics/cues.vtt"].startswith(b"WEBVTT")
    assert json.loads(api.objects[PREFIX + "lyrics/words.json"]) == LYRICS
    assert json.loads(api.objects[PREFIX + "visualizer.json"]) == VIS
    assert media.renders == [] and len(media.mixes) == 1
    mixed = media.mixes[0]
    assert mixed["names"] == separated.STEM_NAMES and mixed["contents"] == STEM_BYTES
    assert (mixed["start_ms"], mixed["duration_ms"], mixed["timeout"]) == (0, 4000, settings.ffmpeg_timeout)
    assert media.audio_inputs == [(str(mixed["path"]), b"RIFF separated")]
    assert media.originals == [(SRC_BYTES, 4000)]
    assert [(w["acc"], w["orig"]) for w in media.waves] == [(b"RIFF separated", b"RIFF original")]
    final_command = next(command for command in media.commands if command[-1].endswith("final.mp4"))
    assert str(mixed["path"]) in final_command and "showwaves" not in " ".join(final_command)
    assert [final_command[i + 1] for i, arg in enumerate(final_command) if arg == "-map"] == ["[v]", "2:a:0"]
    assert result.output["revision_id"] == REV and result.output["render_config_hash"] == CONFIG
    assert result.output["manifest"]["storage_key"] == PREFIX + "manifest.json"
    assert result.assets == [] and list(settings.workspace_root.iterdir()) == []


def test_separated_package_video_source_maps_picture_and_mixed_audio_only(api, client, settings, media, monkeypatch):
    job = separated_package_job(
        api,
        source={"key": SRC_KEY, "sha256": SRC_SHA, "media_kind": "video", "duration_ms": 4000},
    )
    forbid_separated_package_synth_and_demucs(monkeypatch)

    run("render_package", job, client, settings)

    assert api.gets.count(SRC_KEY) == 1 and SF_KEY not in api.gets
    command = next(command for command in media.commands if command[-1].endswith("final.mp4"))
    assert [command[i + 1] for i, arg in enumerate(command) if arg == "-map"] == ["0:0", "1:a:0"]
    inputs = [command[i + 1] for i, arg in enumerate(command) if arg == "-i"]
    assert len(inputs) == 2 and Path(inputs[0]).name == "source"
    assert inputs[1] == str(media.mixes[0]["path"])
    assert "0:a" not in " ".join(command)


@pytest.mark.parametrize("failure", ["size", "hash", "mix", "encode", "probe", "export", "video"])
def test_separated_package_failures_have_no_fallback_uploads_or_publication(
    api, client, settings, media, monkeypatch, failure
):
    job = separated_package_job(api)
    forbid_separated_package_synth_and_demucs(monkeypatch)
    drums_key = job.input["stems"]["drums"]["storage_key"]
    expected_code = "input_integrity"
    if failure == "size":
        api.objects[drums_key] += b"unexpected"
    elif failure == "hash":
        corrupted = bytearray(api.objects[drums_key])
        corrupted[0] ^= 1
        api.objects[drums_key] = bytes(corrupted)
    elif failure == "mix":
        expected_code = "invalid_output"

        def fail_mix(*args, **kwargs):
            raise StageError("invalid_output", "mix failed", False)

        monkeypatch.setattr(separated, "mix_no_vocals", fail_mix)
    elif failure == "encode":
        expected_code = "encode_failed"

        def fail_encode(*args, **kwargs):
            raise StageError("encode_failed", "encode failed", False)

        monkeypatch.setattr(package, "encode_audio", fail_encode)
    elif failure == "probe":
        expected_code = "invalid_probe"

        def fail_probe(*args, **kwargs):
            raise StageError("invalid_probe", "probe failed", False)

        monkeypatch.setattr(ffmpeg, "probe", fail_probe)
    elif failure == "export":
        expected_code = "invalid_input"

        def fail_export(score):
            raise ValueError("score export failed")

        monkeypatch.setattr(render, "score_to_midi_bytes", fail_export)
    else:
        expected_code = "encode_failed"

        def fail_video(*args, **kwargs):
            raise StageError("encode_failed", "video failed", False)

        monkeypatch.setattr(render, "_final_video", fail_video)

    with pytest.raises(StageError) as error:
        run("render_package", job, client, settings)

    assert (error.value.code, error.value.retryable) == (expected_code, False)
    assert api.puts == [] and media.renders == []
    # the source is fetched only after the accompaniment is mixed, encoded and checked
    assert (SRC_KEY in api.gets) == (failure in ("export", "video")) and SF_KEY not in api.gets
    assert all(not key.startswith(f"packages/{PROD}/") for key in api.objects)
    assert list(settings.workspace_root.iterdir()) == []


@pytest.mark.parametrize("mismatch", ["source", "input_revision", "api_revision"])
def test_separated_package_source_and_revision_mismatches_fail_before_storage(
    api, client, settings, media, monkeypatch, mismatch
):
    if mismatch == "source":
        other_sha = "cd" * 32
        other_key = f"sources/{PROD}/{other_sha}"
        job = separated_package_job(
            api,
            source_key=other_key,
            source={"key": other_key, "sha256": other_sha, "media_kind": "audio", "duration_ms": 4000},
        )
    else:
        job = separated_package_job(api)
        if mismatch == "input_revision":
            job.input["revision_id"] = "9b2c7048-23ef-45aa-9767-efabf17fbf55"
        else:
            api.revision["id"] = "9b2c7048-23ef-45aa-9767-efabf17fbf55"
    forbid_separated_package_synth_and_demucs(monkeypatch)

    with pytest.raises(StageError) as error:
        run("render_package", job, client, settings)

    assert (error.value.code, error.value.retryable) == ("invalid_input", False)
    assert api.gets == [] and api.puts == [] and api.checkpoints == []
    assert media.renders == [] and media.mixes == []


def test_unknown_package_accompaniment_mode_is_invalid_before_side_effects(api, client, settings, media):
    job = package_job(accompaniment_mode="unknown")
    with pytest.raises(StageError) as error:
        run("render_package", job, client, settings)
    assert (error.value.code, error.value.retryable) == ("invalid_input", False)
    assert api.gets == [] and api.puts == [] and media.renders == [] and media.mixes == []


@pytest.mark.skipif(shutil.which("ffmpeg") is None or shutil.which("ffprobe") is None, reason="FFmpeg not installed")
def test_real_ffmpeg_separated_package_pcm_depends_on_stems_not_score_edits(
    api, client, settings, tmp_path, monkeypatch
):
    rate = 44100
    time = np.arange(rate) / rate

    def wav_bytes(values):
        stereo = np.repeat(np.asarray(values)[:, None], 2, axis=1)
        pcm = np.rint(np.clip(stereo, -1.0, 1.0) * 32767).astype("<i2")
        buffer = io.BytesIO()
        with wave.open(buffer, "wb") as out:
            out.setnchannels(2)
            out.setsampwidth(2)
            out.setframerate(rate)
            out.writeframes(pcm.tobytes())
        return buffer.getvalue()

    stem_bytes = {
        "drums": wav_bytes(0.05 * np.sin(2 * np.pi * 220 * time)),
        "bass": wav_bytes(0.04 * np.sin(2 * np.pi * 330 * time)),
        "other": wav_bytes(0.03 * np.sin(2 * np.pi * 440 * time)),
    }
    api.revision["score"] = {
        "schema_version": 1, "duration_ms": 1000, "ppq": 480, "tempos": [{"time_ms": 0, "bpm": 120.0}],
        "tracks": [track("Lead", [note("first-revision", 60, 0, 500)])],
    }
    api.revision["lyrics"] = {"schema_version": 1, "duration_ms": 1000, "language": "ru", "lines": []}
    production = {"title": "T", "artist": "", "language": "ru", "duration_ms": 1000}
    # A real decodable source: packages decode it for the original track.
    source_bytes = wav_bytes(0.2 * np.sin(2 * np.pi * 5000 * time))
    source_sha = sha(source_bytes)
    source_key = f"sources/{PROD}/{source_sha}"
    api.objects[source_key] = source_bytes
    source = {"key": source_key, "sha256": source_sha, "media_kind": "audio", "duration_ms": 1000}
    forbid_separated_package_synth_and_demucs(monkeypatch)
    # This test is about the audio; the generated cover (fonts) has its own tests.
    # The real FFmpeg visualizer reads the cover, so the stand-in is a real JPEG.
    def plain_cover(wav, out, **kw):
        Image.new("RGB", (16, 16), (16, 24, 40)).save(out, "JPEG")
        return out

    monkeypatch.setattr("karaoke_worker.cover.render_cover", plain_cover)

    first = run("render_package", separated_package_job(api, stem_bytes=stem_bytes, production=production, source=source,
                                                        source_key=source_key, source_sha256=source_sha), client, settings)
    first_flac = api.objects[PREFIX + "audio/accompaniment.flac"]
    first_manifest = json.loads(api.objects[PREFIX + "manifest.json"])
    assert first.output["revision_id"] == REV and first_manifest["revision_id"] == REV

    second_revision = "9b2c7048-23ef-45aa-9767-efabf17fbf55"
    api.revision["id"] = second_revision
    api.revision["score"]["tracks"] = [track("Edited", [note("second-revision", 67, 100, 700)])]
    second = run(
        "render_package",
        separated_package_job(api, stem_bytes=stem_bytes, job_revision=second_revision, production=production,
                              source=source, source_key=source_key, source_sha256=source_sha),
        client,
        settings,
    )
    second_flac = api.objects[PREFIX + "audio/accompaniment.flac"]
    second_manifest = json.loads(api.objects[PREFIX + "manifest.json"])
    assert second.output["revision_id"] == second_revision and second_manifest["revision_id"] == second_revision

    def decode_flac(data, name):
        path = tmp_path / name
        path.write_bytes(data)
        return subprocess.run(
            ["ffmpeg", "-nostdin", "-v", "error", "-i", str(path), "-map", "0:a:0", "-f", "s16le", "-"],
            check=True, capture_output=True, timeout=60,
        ).stdout

    first_pcm = decode_flac(first_flac, "first.flac")
    second_pcm = decode_flac(second_flac, "second.flac")
    assert len(first_pcm) == rate * 2 * 2 and any(first_pcm)
    assert first_pcm == second_pcm
    assert SF_KEY not in api.gets and api.gets.count(source_key) == 2  # once per package
    assert PREFIX + "audio/original.m4a" in api.puts and PREFIX + "visualizer/waves.json" in api.puts
    assert all(key.startswith(PREFIX) for key in api.puts)


@pytest.mark.skipif(shutil.which("ffmpeg") is None or shutil.which("ffprobe") is None, reason="FFmpeg not installed")
def test_real_ffmpeg_separated_preview_uses_absolute_offsets_and_clip_relative_aac(api, client, settings, monkeypatch):
    rate = 44100
    time = np.arange(3 * rate) / rate
    envelope = np.repeat(np.array([0.05, 0.2, 0.4]), rate)
    samples = {
        "drums": np.sin(2 * np.pi * 440 * time) * envelope,
        "bass": np.zeros(3 * rate),
        "other": np.zeros(3 * rate),
    }

    def wav_bytes(values):
        stereo = np.repeat(np.asarray(values)[:, None], 2, axis=1)
        pcm = np.rint(np.clip(stereo, -1.0, 1.0) * 32767).astype("<i2")
        buffer = io.BytesIO()
        with wave.open(buffer, "wb") as out:
            out.setnchannels(2)
            out.setsampwidth(2)
            out.setframerate(rate)
            out.writeframes(pcm.tobytes())
        return buffer.getvalue()

    job = separated_preview_job(api, stem_bytes={name: wav_bytes(values) for name, values in samples.items()})
    forbid_synth_revision_source_and_demucs(monkeypatch)
    result = run("render_preview", job, client, settings)

    uploaded = settings.workspace_root.parent / "uploaded-separated-preview.m4a"
    uploaded.write_bytes(api.objects[result.output["preview"]["storage_key"]])
    body = ffmpeg.probe(uploaded, timeout=60, cancel_event=None)
    stream = body["streams"][0]
    assert stream["codec_name"] == "aac"
    assert abs(float(stream["duration"]) * 1000 - 1500) <= 40
    assert abs(float(stream.get("start_time", 0))) <= 0.001

    decoded = subprocess.run(
        ["ffmpeg", "-nostdin", "-v", "error", "-i", str(uploaded), "-map", "0:a:0",
         "-ac", "1", "-ar", str(rate), "-f", "f32le", "-"],
        check=True, capture_output=True, timeout=60,
    ).stdout
    pcm = np.frombuffer(decoded, dtype="<f4")
    early = pcm[rate // 10:4 * rate // 10]
    late = pcm[11 * rate // 10:14 * rate // 10]
    early_rms = np.sqrt(np.mean(early ** 2))
    late_rms = np.sqrt(np.mean(late ** 2))
    assert 1.7 < late_rms / early_rms < 2.3
    assert list(settings.workspace_root.iterdir()) == []


def test_fluidsynth_timeout_setting():
    assert Settings().fluidsynth_timeout == 1800.0
    assert Settings.from_env({"KARAOKE_FLUIDSYNTH_TIMEOUT_S": "60"}).fluidsynth_timeout == 60.0
    with pytest.raises(SystemExit):
        Settings.from_env({"KARAOKE_FLUIDSYNTH_TIMEOUT_S": "0"})


def test_cover_font_dir_setting():
    assert Settings().cover_font_dir == Path("/usr/share/fonts/truetype/dejavu")
    assert Settings.from_env({"COVER_FONT_DIR": "/opt/fonts"}).cover_font_dir == Path("/opt/fonts")
    assert Settings.from_env({"COVER_FONT_DIR": ""}).cover_font_dir == Path("/usr/share/fonts/truetype/dejavu")


@pytest.fixture
def real_five_stem_mix(media, monkeypatch):
    """Run the real mix_no_vocals command builder, recording the ffmpeg command it builds."""
    commands = []

    def mix(stems, workdir, *, start_ms, duration_ms, timeout, cancel_event):
        out = media.mix(stems, workdir, start_ms=start_ms, duration_ms=duration_ms, timeout=timeout,
                        cancel_event=cancel_event)
        monkeypatch.setattr(separated, "run_bounded", lambda command, *a, **kw: commands.append(list(command)))
        monkeypatch.setattr(separated.ffmpeg, "decoded_pcm_frames", lambda body: package.frames_for(duration_ms))
        REAL_MIX_NO_VOCALS(stems, workdir, start_ms=start_ms, duration_ms=duration_ms, timeout=timeout,
                           cancel_event=cancel_event)
        return out

    monkeypatch.setattr(separated, "mix_no_vocals", mix)
    return commands


def _five_stem_graph(commands):
    assert len(commands) == 1
    inputs = [commands[0][i + 1] for i, arg in enumerate(commands[0]) if arg == "-i"]
    assert [Path(p).name for p in inputs] == [f"{n}.wav" for n in separated.BASE_STEMS + separated.EXTRA_STEMS]
    return commands[0][commands[0].index("-filter_complex") + 1]


def test_five_stem_preview_downloads_five_stems_and_mixes_five_inputs(api, client, settings, media, real_five_stem_mix):
    job = separated_preview_job(api, stem_bytes=FIVE_STEM_BYTES, demucs_model="htdemucs_6s")
    run("render_preview", job, client, settings)
    names = separated.BASE_STEMS + separated.EXTRA_STEMS
    assert api.gets == [job.input["stems"][name]["storage_key"] for name in names]
    assert media.mixes[0]["names"] == names
    assert "amix=inputs=5" in _five_stem_graph(real_five_stem_mix)


def test_five_stem_package_downloads_five_stems_and_lists_them_in_the_manifest(
    api, client, settings, media, real_five_stem_mix
):
    job = separated_package_job(api, stem_bytes=FIVE_STEM_BYTES, demucs_model="htdemucs_6s")
    run("render_package", job, client, settings)
    names = separated.BASE_STEMS + separated.EXTRA_STEMS
    assert api.gets == [job.input["stems"][name]["storage_key"] for name in names] + [SRC_KEY]
    assert "amix=inputs=5" in _five_stem_graph(real_five_stem_mix)
    manifest = json.loads(api.objects[PREFIX + "manifest.json"])
    validate_contract("manifest_v2", manifest)
    assert manifest["accompaniment"]["demucs_model"] == "htdemucs_6s"
    assert list(manifest["accompaniment"]["stems"]) == list(names)
    assert manifest["accompaniment"]["stems"]["piano"]["size_bytes"] == len(FIVE_STEM_BYTES["piano"])


def _fail_original(code, retryable=False, before=None):
    def decode(source, out, *, duration_ms, timeout, cancel_event):
        if before is not None:
            before()
        raise StageError(code, f"original failed: {code}", retryable)
    return decode


@pytest.mark.parametrize("code", ["encode_failed", "duration_drift", "invalid_output"])
def test_original_track_failure_publishes_the_package_without_it(api, client, settings, media, monkeypatch, code):
    # The original track is optional: an undecodable audio stream must not fail the render.
    media.source_streams = AUDIO_SOURCE_STREAMS
    monkeypatch.setattr("karaoke_worker.original.decode_wav", _fail_original(code))
    run("render_package", package_job(), client, settings)
    assert api.puts[-1] == PREFIX + "manifest.json"
    assert PREFIX + "audio/original.m4a" not in api.puts
    manifest = json.loads(api.objects[PREFIX + "manifest.json"].decode("utf-8"))
    assert "audio/original.m4a" not in [f["path"] for f in manifest["files"]]
    # the waves then carry only the accompaniment
    assert [w["orig"] for w in media.waves] == [None]


def test_original_track_encode_failure_leaves_no_partial_file(api, client, settings, media, monkeypatch):
    media.source_streams = AUDIO_SOURCE_STREAMS

    def encode_aac(wav, m4a, *, timeout, cancel_event):
        Path(m4a).write_bytes(b"partial")
        raise StageError("encode_failed", "aac failed", False)

    monkeypatch.setattr("karaoke_worker.package.encode_aac", encode_aac)
    run("render_package", package_job(), client, settings)
    assert PREFIX + "audio/original.m4a" not in api.puts
    assert api.puts[-1] == PREFIX + "manifest.json"


def test_original_track_timeout_still_fails_the_render(api, client, settings, media, monkeypatch):
    media.source_streams = AUDIO_SOURCE_STREAMS
    monkeypatch.setattr("karaoke_worker.original.decode_wav", _fail_original("process_timeout", True))
    with pytest.raises(StageError) as err:
        run("render_package", package_job(), client, settings)
    assert err.value.code == "process_timeout"
    assert PREFIX + "manifest.json" not in api.puts


def test_original_track_cancellation_aborts_the_render(api, client, settings, media, monkeypatch):
    media.source_streams = AUDIO_SOURCE_STREAMS
    ctx = JobContext(job=package_job(), client=client)
    monkeypatch.setattr("karaoke_worker.original.decode_wav",
                        _fail_original("process_cancelled", True, before=ctx.lease_lost.set))
    handler = pipeline.make_handlers(settings, transcriber=object())["render_package"]
    with pytest.raises(LeaseLost):
        handler(ctx)
    assert PREFIX + "manifest.json" not in api.puts


def test_original_track_failure_after_lease_loss_aborts_the_render(api, client, settings, media, monkeypatch):
    # A non-cancel failure seen after the lease is gone must not be swallowed.
    media.source_streams = AUDIO_SOURCE_STREAMS
    ctx = JobContext(job=package_job(), client=client)
    monkeypatch.setattr("karaoke_worker.original.decode_wav",
                        _fail_original("encode_failed", before=ctx.lease_lost.set))
    handler = pipeline.make_handlers(settings, transcriber=object())["render_package"]
    with pytest.raises(LeaseLost):
        handler(ctx)
    assert PREFIX + "manifest.json" not in api.puts
