"""Real FluidSynth + FFmpeg package rendering on a five-second fixture (slow).

Needs ``fluidsynth``, ``ffmpeg`` and ``ffprobe`` on PATH and
``KARAOKE_TEST_SOUNDFONT`` pointing to a redistributable SoundFont outside git
(e.g. FluidR3_GM.sf2 from Debian's ``fluid-soundfont-gm``, MIT licence). See
README "Real render test" for the throwaway container command.
"""

import hashlib
import json
import os
import re
import shutil
import subprocess
import time
import uuid
import wave
from pathlib import Path

import httpx
import numpy as np
import pytest

from karaoke_worker import manifest as mf
from karaoke_worker import pipeline
from karaoke_worker.api_client import ApiClient, ClientConfig, Job
from karaoke_worker.contracts import validate_contract
from karaoke_worker.main import JobContext
from karaoke_worker.pipeline import Settings

from .test_real_pipeline import (MIX_VERSION, STEM_NAMES, assert_lossless_stereo_equal, assert_reference_audio,
                                 reference_no_vocals_mix)

pytestmark = pytest.mark.slow

SOUNDFONT = os.environ.get("KARAOKE_TEST_SOUNDFONT", "")
needs_tools = pytest.mark.skipif(
    not (SOUNDFONT and Path(SOUNDFONT).is_file() and shutil.which("fluidsynth") and shutil.which("ffmpeg") and shutil.which("ffprobe")),
    reason="needs fluidsynth, ffmpeg, ffprobe and KARAOKE_TEST_SOUNDFONT")
needs_ffmpeg = pytest.mark.skipif(
    not (shutil.which("ffmpeg") and shutil.which("ffprobe")),
    reason="separated real rendering needs ffmpeg and ffprobe, not FluidSynth or a SoundFont")

PROD = "e0af75c1-b57f-4a24-b2ff-a0f775aaf37f"
REV = "8b2c7048-23ef-45aa-9767-efabf17fbf55"
SF_ID = "4b6f6c0e-2f9a-4f3e-9d55-2a1c7e0d9b11"
DURATION = 5000
NS = uuid.UUID("6a1f9c1e-4b2d-4c8e-9a71-3f5e2d1c0b9a")


def uid(n):
    return str(uuid.uuid5(NS, n))


def fixture_score():
    notes = [{"id": uid(f"n{i}"), "pitch": p, "start_ms": i * 500, "duration_ms": 450, "velocity": 100}
             for i, p in enumerate([60, 62, 64, 65, 67, 69, 71, 72, 74])]
    bass = [{"id": uid(f"b{i}"), "pitch": 36 + (i % 2) * 7, "start_ms": i * 1000, "duration_ms": 900, "velocity": 110} for i in range(5)]
    return {"schema_version": 1, "duration_ms": DURATION, "ppq": 480,
            "tempos": [{"time_ms": 0, "bpm": 120.0}, {"time_ms": 2500, "bpm": 90.0}],
            "tracks": [
                {"id": uid("t1"), "name": "Piano", "kind": "pitched", "channel": 0, "program": 0, "volume": 110, "pan": 64,
                 "muted": False, "notes": notes},
                {"id": uid("t2"), "name": "Bass", "kind": "pitched", "channel": 1, "program": 33, "volume": 110, "pan": 64,
                 "muted": False, "notes": bass},
                {"id": uid("t3"), "name": "Drums", "kind": "drums", "channel": 9, "program": 0, "volume": 120, "pan": 64,
                 "muted": False, "notes": [{"id": uid(f"d{i}"), "pitch": 36, "start_ms": i * 500, "duration_ms": 80, "velocity": 120}
                                           for i in range(10)]},
            ]}


LYRICS = {"schema_version": 1, "duration_ms": DURATION, "language": "ru", "lines": [
    {"id": uid("l1"), "text": "Привет, <мир> & друзья", "start_ms": 500, "end_ms": 2000, "confidence": 0.9,
     "words": [{"text": "Привет,", "start_ms": 500, "end_ms": 1100, "confidence": 0.9}]},
    {"id": uid("l2"), "text": "Second line", "start_ms": 2500, "end_ms": 4500, "confidence": 0.8, "words": []}]}
VIS = {"schema_version": 1, "theme": "dark", "background": "#101828", "foreground": "#F4F4F5", "show_wave": True}


class Api:
    def __init__(self, objects, score=None):
        self.objects, self.puts, self.gets = dict(objects), [], []
        self.score = score

    def __call__(self, request):
        if request.url.host == "api.test":
            body = json.loads(request.content)
            if request.url.path == "/internal/v1/assets/sign":
                return httpx.Response(200, json={"method": body["operation"], "url": "http://minio.test/" + body["key"], "headers": {}})
            if request.url.path.endswith("/revision"):
                return httpx.Response(200, json={"id": REV, "production_id": PROD, "score": self.score or fixture_score(),
                                                 "lyrics": LYRICS, "visualizer": VIS})
            return httpx.Response(200, json={})
        key = request.url.path.lstrip("/")
        if request.method == "PUT":
            self.puts.append(key)
            self.objects[key] = request.read()
            return httpx.Response(200)
        self.gets.append(key)
        return httpx.Response(200, content=self.objects[key]) if key in self.objects else httpx.Response(404)


def ffprobe(path):
    out = subprocess.run(["ffprobe", "-v", "error", "-show_streams", "-show_format", "-of", "json", str(path)],
                         check=True, capture_output=True).stdout
    return json.loads(out)


def tone_db(path, freq):
    """Level (dB) of the single FFT bin at ``freq`` Hz of the first audio stream (mono, 44.1 kHz)."""
    import numpy as np
    raw = subprocess.run(["ffmpeg", "-nostdin", "-v", "error", "-i", str(path), "-map", "0:a:0", "-ac", "1", "-ar", "44100",
                          "-f", "f32le", "-"], capture_output=True, check=True).stdout
    x = np.frombuffer(raw, dtype=np.float32)[: 44100 * (DURATION // 1000)]
    spectrum = np.abs(np.fft.rfft(x)) / len(x)
    k = int(round(freq * len(x) / 44100))
    return float(20 * np.log10(spectrum[k - 1:k + 2].max() + 1e-12))


def render(tmp_path, media_kind, source_bytes):
    sf_bytes = Path(SOUNDFONT).read_bytes()
    sf_sha = hashlib.sha256(sf_bytes).hexdigest()
    src_sha = hashlib.sha256(source_bytes).hexdigest()
    sf_key, src_key = f"soundfonts/{SF_ID}/{sf_sha}.sf2", f"sources/{PROD}/{src_sha}"
    job_id = str(uuid.uuid4())
    config = "c0" * 32
    api = Api({sf_key: sf_bytes, src_key: source_bytes})
    job = Job(id=job_id, kind="render_package", production_id=PROD, revision_id=REV, input_hash=config, attempt=1,
              lease_token="lease", parameters={},
              input={"package_id": job_id, "revision_id": REV, "render_config_hash": config, "renderer_version": "test",
                     "source_key": src_key, "source": {"key": src_key, "sha256": src_sha, "media_kind": media_kind, "duration_ms": DURATION},
                     "soundfont": {"id": SF_ID, "version": "test", "sha256": sf_sha, "storage_key": sf_key},
                     "production": {"title": "Fixture", "artist": "Test", "language": "ru", "duration_ms": DURATION},
                     "cover": None, "allow_empty_score": False, "model_versions": {}})
    client = ApiClient(ClientConfig(api_base="http://api.test", worker_token="t" * 40, worker_id="w", connect_retries=0),
                       transport=httpx.MockTransport(api))
    settings = Settings(workspace_root=tmp_path / "ws")
    started = time.monotonic()
    result = pipeline.make_handlers(settings, transcriber=object())["render_package"](JobContext(job=job, client=client))
    elapsed = time.monotonic() - started
    out = tmp_path / "out"
    prefix = f"productions/{PROD}/working/render_package/{job_id}/"  # staging prefix
    for key, data in api.objects.items():
        if key.startswith(prefix):
            target = out.joinpath(*key[len(prefix):].split("/"))
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(data)
    assert_uploads(api, prefix)
    return result, out, elapsed


def assert_uploads(api, prefix):
    """Every manifest file (the optional original track and waves included), then the manifest last."""
    manifest = json.loads(api.objects[prefix + "manifest.json"])
    assert api.puts[-1] == prefix + "manifest.json"
    assert sorted(api.puts[:-1]) == sorted(prefix + f["path"] for f in manifest["files"])
    # Every fixture source carries audio, so every package publishes the original track.
    assert prefix + "audio/original.m4a" in api.puts


def check_package(out, label, elapsed):
    manifest = json.loads((out / "manifest.json").read_text(encoding="utf-8"))
    validate_contract("manifest_v2" if manifest["format_version"] == 2 else "manifest", manifest)
    mf.verify_files(manifest, out)
    mp4 = ffprobe(out / "video" / "final.mp4")
    kinds = [(s["codec_type"], s["codec_name"]) for s in mp4["streams"]]
    assert kinds == [("video", "h264"), ("audio", "aac")], kinds
    for s in mp4["streams"]:
        assert abs(float(s["duration"]) * 1000 - DURATION) <= 33, s
    for name, codec in (("accompaniment.flac", "flac"), ("accompaniment.m4a", "aac")):
        body = ffprobe(out / "audio" / name)
        assert [s["codec_name"] for s in body["streams"]] == [codec]
        assert abs(float(body["streams"][0]["duration"]) * 1000 - DURATION) <= 33
    print(f"\n[{label}] render {elapsed:.1f}s; renderer_versions={manifest['renderer_versions']}; "
          f"video={mp4['streams'][0]['width']}x{mp4['streams'][0]['height']} {mp4['streams'][0]['avg_frame_rate']} "
          f"durations={[s['duration'] for s in mp4['streams']]}; files={[(f['path'], f['size_bytes']) for f in manifest['files']]}")
    return manifest


@needs_tools
def test_real_audio_source_package(tmp_path):
    source = tmp_path / "src.wav"
    subprocess.run(["ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", f"sine=f=5000:d={DURATION / 1000}", str(source)], check=True)
    result, out, elapsed = render(tmp_path, "audio", source.read_bytes())
    manifest = check_package(out, "audio source", elapsed)
    assert result.output["manifest"]["sha256"] == hashlib.sha256((out / "manifest.json").read_bytes()).hexdigest()
    assert manifest["renderer_versions"]["fluidsynth"] and manifest["renderer_versions"]["ffmpeg"]
    # synthesized audio is audible
    import numpy as np
    raw = subprocess.run(["ffmpeg", "-nostdin", "-v", "error", "-i", str(out / "audio" / "accompaniment.flac"), "-f", "f32le", "-"],
                         capture_output=True, check=True).stdout
    assert np.abs(np.frombuffer(raw, dtype=np.float32)).max() > 0.01


@needs_tools
def test_real_video_source_package_contains_only_synthesized_audio(tmp_path):
    source = tmp_path / "src.mp4"
    subprocess.run(["ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", f"testsrc=s=640x360:r=25:d={DURATION / 1000}",
                    "-f", "lavfi", "-i", f"sine=f=5000:d={DURATION / 1000}:sample_rate=44100", "-af", "volume=0.9",
                    "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", str(source)], check=True)
    source_tone = tone_db(source, 5000)
    result, out, elapsed = render(tmp_path, "video", source.read_bytes())
    check_package(out, "video source", elapsed)
    mp4 = ffprobe(out / "video" / "final.mp4")
    assert (mp4["streams"][0]["width"], mp4["streams"][0]["height"]) == (640, 360)
    final_tone = tone_db(out / "video" / "final.mp4", 5000)
    synth_tone = tone_db(out / "audio" / "accompaniment.flac", 5000)
    print(f"[video source] 5 kHz source tone bin: source {source_tone:.1f} dB, final.mp4 {final_tone:.1f} dB, "
          f"synthesized flac {synth_tone:.1f} dB")
    # The source's pure 5 kHz tone is absent from the published video audio.
    assert final_tone < source_tone - 40


@needs_tools
def test_real_preview_has_requested_duration(tmp_path):
    sf_bytes = Path(SOUNDFONT).read_bytes()
    sf_sha = hashlib.sha256(sf_bytes).hexdigest()
    sf_key = f"soundfonts/{SF_ID}/{sf_sha}.sf2"
    api = Api({sf_key: sf_bytes})
    job = Job(id=str(uuid.uuid4()), kind="render_preview", production_id=PROD, revision_id=REV, input_hash="d1" * 32, attempt=1,
              lease_token="lease", parameters={},
              input={"revision_id": REV, "start_ms": 1200, "end_ms": 3700, "renderer_version": "test",
                     "soundfont": {"id": SF_ID, "version": "test", "sha256": sf_sha, "storage_key": sf_key}})
    client = ApiClient(ClientConfig(api_base="http://api.test", worker_token="t" * 40, worker_id="w", connect_retries=0),
                       transport=httpx.MockTransport(api))
    result = pipeline.make_handlers(Settings(workspace_root=tmp_path / "ws"), transcriber=object())["render_preview"](
        JobContext(job=job, client=client))
    key = result.output["preview"]["storage_key"]
    path = tmp_path / "preview.m4a"
    path.write_bytes(api.objects[key])
    body = ffprobe(path)
    assert [s["codec_name"] for s in body["streams"]] == ["aac"]
    assert abs(float(body["streams"][0]["duration"]) * 1000 - 2500) <= 33
    print(f"\n[preview] 1200..3700 ms -> {body['streams'][0]['duration']} s, bit_rate {body['format'].get('bit_rate')}")


def separated_material(tmp_path):
    """Persist three known PCM stems plus a loud vocals decoy in mock storage."""
    directory = tmp_path / "separated-inputs"
    directory.mkdir(parents=True, exist_ok=True)
    separation_hash = "ab" * 32
    objects, descriptors, stems = {}, {}, {}
    time_axis = np.arange(DURATION * 44100 // 1000) / 44100
    for name, frequency, amplitude in (("drums", 220, 0.12), ("bass", 330, 0.10), ("other", 440, 0.08)):
        left = amplitude * np.sin(2 * np.pi * frequency * time_axis)
        right = amplitude * 0.6 * np.sin(2 * np.pi * frequency * 1.5 * time_axis + 0.3)
        samples = np.rint(np.column_stack((left, right)) * 32767).astype("<i2")
        path = directory / f"{name}.wav"
        with wave.open(str(path), "wb") as out:
            out.setnchannels(2)
            out.setsampwidth(2)
            out.setframerate(44100)
            out.writeframes(samples.tobytes())
        body = path.read_bytes()
        key = f"productions/{PROD}/working/separate/{separation_hash}/{name}.wav"
        objects[key] = body
        descriptors[name] = {"kind": f"stem_{name}", "storage_key": key, "mime": "audio/wav",
                             "size_bytes": len(body), "sha256": hashlib.sha256(body).hexdigest()}
        stems[name] = path
    vocals_key = f"productions/{PROD}/working/separate/{separation_hash}/vocals.wav"
    with wave.open(str(directory / "vocals.wav"), "wb") as out:
        out.setnchannels(2)
        out.setsampwidth(2)
        out.setframerate(44100)
        loud = np.rint(0.9 * np.sin(2 * np.pi * 5000 * time_axis) * 32767).astype("<i2")
        out.writeframes(np.repeat(loud[:, None], 2, axis=1).tobytes())
    objects[vocals_key] = (directory / "vocals.wav").read_bytes()
    return objects, descriptors, stems, vocals_key


def separated_input(descriptors):
    return {"accompaniment_mode": "demucs_no_vocals", "source_sha256": "cd" * 32,
            "demucs_model": "htdemucs", "mix_version": MIX_VERSION, "stems": descriptors}


def render_separated(tmp_path, media_kind, source_bytes, score=None):
    objects, descriptors, stems, vocals_key = separated_material(tmp_path)
    src_sha = hashlib.sha256(source_bytes).hexdigest()
    src_key = f"sources/{PROD}/{src_sha}"
    objects[src_key] = source_bytes
    job_id = str(uuid.uuid4())
    config = "c1" * 32
    api = Api(objects, score=score)
    job_input = {"package_id": job_id, "revision_id": REV, "render_config_hash": config, "renderer_version": "test",
                 "source_key": src_key, "source": {"key": src_key, "sha256": src_sha, "media_kind": media_kind,
                                                   "duration_ms": DURATION},
                 "production": {"title": "Separated fixture", "artist": "Test", "language": "ru", "duration_ms": DURATION},
                 "cover": None, "allow_empty_score": False, "model_versions": {},
                 **separated_input(descriptors), "source_sha256": src_sha}
    job = Job(id=job_id, kind="render_package", production_id=PROD, revision_id=REV, input_hash=config, attempt=1,
              lease_token="lease", parameters={}, input=job_input)
    client = ApiClient(ClientConfig(api_base="http://api.test", worker_token="t" * 40, worker_id="w", connect_retries=0),
                       transport=httpx.MockTransport(api))
    started = time.monotonic()
    result = pipeline.make_handlers(Settings(workspace_root=tmp_path / "ws"), transcriber=object())["render_package"](
        JobContext(job=job, client=client))
    elapsed = time.monotonic() - started
    out = tmp_path / "separated-out"
    prefix = f"productions/{PROD}/working/render_package/{job_id}/"
    for key, data in api.objects.items():
        if key.startswith(prefix):
            target = out.joinpath(*key[len(prefix):].split("/"))
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(data)
    assert_uploads(api, prefix)
    return result, out, elapsed, api, stems, descriptors, vocals_key, src_key


@needs_ffmpeg
@pytest.mark.parametrize("media_kind", ["audio", "video"])
def test_real_separated_package_matches_independent_exact_stem_mix(tmp_path, media_kind):
    source = tmp_path / f"separated-source.{ 'wav' if media_kind == 'audio' else 'mp4'}"
    if media_kind == "audio":
        subprocess.run(["ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i",
                        f"sine=f=5000:d={DURATION / 1000}:sample_rate=44100", "-af", "volume=0.9", str(source)], check=True)
        score = fixture_score()
        for track in score["tracks"]:
            track["notes"] = []  # empty scores are valid in separated mode
    else:
        subprocess.run(["ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i",
                        f"testsrc=s=640x360:r=25:d={DURATION / 1000}", "-f", "lavfi", "-i",
                        f"sine=f=5000:d={DURATION / 1000}:sample_rate=44100", "-af", "volume=0.9",
                        "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", str(source)], check=True)
        score = None
    result, out, elapsed, api, stems, descriptors, vocals_key, src_key = render_separated(
        tmp_path, media_kind, source.read_bytes(), score=score)
    manifest = check_package(out, f"separated {media_kind} source", elapsed)
    assert result.output["manifest"]["sha256"] == hashlib.sha256((out / "manifest.json").read_bytes()).hexdigest()
    assert manifest["format_version"] == 2 and "soundfont" not in manifest
    accompaniment = manifest["accompaniment"]
    assert accompaniment["mode"] == "demucs_no_vocals" and accompaniment["demucs_model"] == "htdemucs"
    assert accompaniment["mix_version"] == "demucs-no-vocals-f32sum-alimiter-1db-v1"
    assert accompaniment["stems"] == {name: {"sha256": descriptors[name]["sha256"], "size_bytes": descriptors[name]["size_bytes"]}
                                      for name in STEM_NAMES}
    assert manifest["renderer_versions"]["worker_format"] == "2"
    assert "fluidsynth" not in manifest["renderer_versions"]
    assert "storage_key" not in json.dumps(manifest) and '"vocals":' not in json.dumps(manifest)

    # Only exact accompaniment stems and the source are downloaded. The source
    # gives the original track (and, for video, the picture); the published
    # accompaniment audio is proved below against the control.
    expected_downloads = {descriptors[name]["storage_key"] for name in STEM_NAMES} | {src_key}
    assert ("visualizer/waves.json" in [f["path"] for f in manifest["files"]]) == (media_kind == "audio")
    assert set(api.gets) == expected_downloads and len(api.gets) == len(expected_downloads)
    assert vocals_key not in api.gets
    reference = reference_no_vocals_mix(stems, tmp_path / "separated-control.wav", start_ms=0, duration_ms=DURATION)
    flac_metric = assert_lossless_stereo_equal(out / "audio/accompaniment.flac", reference,
                                               "real separated FLAC vs control")
    m4a_metric = assert_reference_audio(out / "audio/accompaniment.m4a", reference, "real separated M4A AAC vs control")
    final_metric = assert_reference_audio(out / "video/final.mp4", reference, "real separated final AAC vs control")
    print(f"[separated {media_kind}] audio evidence: {flac_metric}; {m4a_metric}; {final_metric}")

    if media_kind == "audio":
        import mido
        midi = mido.MidiFile(out / "score/score.mid")
        assert not [m for track in midi.tracks for m in track if m.type == "note_on" and m.velocity > 0]
        assert (out / "score/score.musicxml").stat().st_size > 0
        assert (out / "lyrics/cues.vtt").stat().st_size > 0
        assert json.loads((out / "lyrics/words.json").read_text(encoding="utf-8")) == LYRICS
        assert json.loads((out / "visualizer.json").read_text(encoding="utf-8")) == VIS


@needs_ffmpeg
def test_separated_audio_oracles_reject_real_mutations(tmp_path):
    source = tmp_path / "mutation-source.wav"
    subprocess.run(["ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i",
                    f"sine=f=5000:d={DURATION / 1000}:sample_rate=44100", str(source)], check=True)
    _, out, _, _, stems, _, _, _ = render_separated(tmp_path, "audio", source.read_bytes())
    reference = reference_no_vocals_mix(stems, tmp_path / "mutation-control.wav", start_ms=0, duration_ms=DURATION)
    mutations = tmp_path / "mutations"
    mutations.mkdir()

    for label, arguments in (
        ("wrong-rate", ["-ar", "32000"]),
        ("mono", ["-ac", "1"]),
        ("swapped-channels", ["-af", "channelmap=map=1|0:channel_layout=stereo"]),
        ("truncated", ["-t", "1"]),
    ):
        mutated = mutations / f"{label}.flac"
        subprocess.run(["ffmpeg", "-nostdin", "-v", "error", "-y", "-i", str(out / "audio/accompaniment.flac"),
                        *arguments, "-c:a", "flac", str(mutated)], check=True)
        with pytest.raises(AssertionError):
            assert_lossless_stereo_equal(mutated, reference, label)

    wrong_m4a = mutations / "wrong-content.m4a"
    subprocess.run(["ffmpeg", "-nostdin", "-v", "error", "-y", "-i", str(out / "audio/accompaniment.m4a"),
                    "-af", "volume=0.5", "-c:a", "aac", str(wrong_m4a)], check=True)
    with pytest.raises(AssertionError):
        assert_reference_audio(wrong_m4a, reference, "wrong M4A content")


@needs_ffmpeg
def test_real_separated_preview_matches_reference_and_needs_no_soundfont(tmp_path):
    objects, descriptors, stems, vocals_key = separated_material(tmp_path)
    api = Api(objects)
    job_input = {"revision_id": REV, "start_ms": 1200, "end_ms": 3700, "renderer_version": "test",
                 **separated_input(descriptors)}
    job = Job(id=str(uuid.uuid4()), kind="render_preview", production_id=PROD, revision_id=REV, input_hash="d2" * 32,
              attempt=1, lease_token="lease", parameters={}, input=job_input)
    client = ApiClient(ClientConfig(api_base="http://api.test", worker_token="t" * 40, worker_id="w", connect_retries=0),
                       transport=httpx.MockTransport(api))
    result = pipeline.make_handlers(Settings(workspace_root=tmp_path / "ws"), transcriber=object())["render_preview"](
        JobContext(job=job, client=client))
    assert result.output["accompaniment_mode"] == "demucs_no_vocals" and result.output["mix_version"] == MIX_VERSION
    assert "soundfont" not in result.output and result.output["renderer_versions"]["worker_format"] == "2"
    path = tmp_path / "separated-preview.m4a"
    path.write_bytes(api.objects[result.output["preview"]["storage_key"]])
    body = ffprobe(path)
    assert [s["codec_name"] for s in body["streams"]] == ["aac"]
    assert abs(float(body["streams"][0]["duration"]) * 1000 - 2500) <= 33
    assert set(api.gets) == {descriptors[name]["storage_key"] for name in STEM_NAMES}
    assert len(api.gets) == 3 and vocals_key not in api.gets
    reference = reference_no_vocals_mix(stems, tmp_path / "separated-preview-control.wav", start_ms=1200, duration_ms=2500)
    metric = assert_reference_audio(path, reference, "real separated preview AAC vs control")
    print(f"[separated preview] 1200..3700 ms; {metric}")
