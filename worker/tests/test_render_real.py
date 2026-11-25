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
from pathlib import Path

import httpx
import pytest

from karaoke_worker import manifest as mf
from karaoke_worker import pipeline
from karaoke_worker.api_client import ApiClient, ClientConfig, Job
from karaoke_worker.contracts import validate_contract
from karaoke_worker.main import JobContext
from karaoke_worker.pipeline import Settings

pytestmark = pytest.mark.slow

SOUNDFONT = os.environ.get("KARAOKE_TEST_SOUNDFONT", "")
needs_tools = pytest.mark.skipif(
    not (SOUNDFONT and Path(SOUNDFONT).is_file() and shutil.which("fluidsynth") and shutil.which("ffmpeg") and shutil.which("ffprobe")),
    reason="needs fluidsynth, ffmpeg, ffprobe and KARAOKE_TEST_SOUNDFONT")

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
    def __init__(self, objects):
        self.objects, self.puts = dict(objects), []

    def __call__(self, request):
        if request.url.host == "api.test":
            body = json.loads(request.content)
            if request.url.path == "/internal/v1/assets/sign":
                return httpx.Response(200, json={"method": body["operation"], "url": "http://minio.test/" + body["key"], "headers": {}})
            if request.url.path.endswith("/revision"):
                return httpx.Response(200, json={"id": REV, "production_id": PROD, "score": fixture_score(), "lyrics": LYRICS,
                                                 "visualizer": VIS})
            return httpx.Response(200, json={})
        key = request.url.path.lstrip("/")
        if request.method == "PUT":
            self.puts.append(key)
            self.objects[key] = request.read()
            return httpx.Response(200)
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
    assert api.puts[-1] == prefix + "manifest.json" and len(api.puts) == 10
    return result, out, elapsed


def check_package(out, label, elapsed):
    manifest = json.loads((out / "manifest.json").read_text(encoding="utf-8"))
    validate_contract("manifest", manifest)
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
