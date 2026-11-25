import json
import shutil
import subprocess
import threading
from pathlib import Path

import pytest

from karaoke_worker.adapters import ffmpeg
from karaoke_worker.adapters.base import StageError
from karaoke_worker.adapters.ffmpeg import IngestResult, ingest

MAX_MS = 1_200_000


def probe_json(duration="2.000000", streams=None):
    if streams is None:
        streams = [{"index": 0, "codec_type": "audio", "codec_name": "mp3", "sample_rate": "48000", "channels": 1,
                    "channel_layout": "mono", "duration": duration}]
    return {"streams": streams, "format": {"format_name": "mp3", "duration": duration, "bit_rate": "128000", "size": "32000",
                                           "tags": {"title": "private tag"}}}


def working_probe(samples=88200, time_base="1/44100"):
    """FFprobe JSON of a decoded working.wav holding ``samples`` PCM frames."""
    return {"streams": [{"codec_type": "audio", "codec_name": "pcm_s16le", "sample_rate": "44100", "channels": 2,
                         "time_base": time_base, "duration_ts": samples, "duration": f"{samples / 44100:.6f}"}],
            "format": {"format_name": "wav", "duration": f"{samples / 44100:.6f}"}}


WORKING_PROBE = working_probe()


class FakeRun:
    """Stands in for run_bounded: answers ffprobe with JSON and fakes ffmpeg."""

    def __init__(self, source_probe, working_probe=WORKING_PROBE, ffmpeg_error=None, probe_error=None):
        self.source_probe, self.working_probe = source_probe, working_probe
        self.ffmpeg_error, self.probe_error = ffmpeg_error, probe_error
        self.calls = []

    def __call__(self, command, timeout, cancel_event, **kw):
        self.calls.append((command, timeout, cancel_event, kw))
        if command[0] == "ffprobe":
            if self.probe_error:
                raise self.probe_error
            target = command[-1]
            body = self.working_probe if target.endswith("working.wav") else self.source_probe
            out = body if isinstance(body, bytes) else json.dumps(body).encode()
            return subprocess.CompletedProcess(command, 0, out, b"")
        if self.ffmpeg_error:
            raise self.ffmpeg_error
        Path(command[-1]).write_bytes(b"RIFF" + b"\0" * 64)
        return subprocess.CompletedProcess(command, 0, b"", b"")


@pytest.fixture
def source(tmp_path):
    p = tmp_path / "source"
    p.write_bytes(b"ID3" + b"\0" * 100)
    return p


def run_ingest(source, tmp_path, fake, monkeypatch, **kw):
    monkeypatch.setattr("karaoke_worker.adapters.ffmpeg.run_bounded", fake)
    args = dict(max_duration_ms=MAX_MS, max_source_bytes=1 << 20, timeout=60, cancel_event=None)
    args.update(kw)
    return ingest(source, tmp_path / "work", **args)


def test_ffprobe_uses_json_and_normalizes_to_44k_stereo_s16(source, tmp_path, monkeypatch):
    fake = FakeRun(probe_json())
    cancel = threading.Event()
    result = run_ingest(source, tmp_path, fake, monkeypatch, cancel_event=cancel)
    probe_cmd, normalize_cmd = fake.calls[0][0], fake.calls[1][0]
    assert probe_cmd == ["ffprobe", "-v", "error", "-show_streams", "-show_format", "-of", "json", str(source)]
    working = tmp_path / "work" / "working.wav"
    assert normalize_cmd == ["ffmpeg", "-nostdin", "-y", "-i", str(source), "-map", "0:a:0", "-ar", "44100", "-ac", "2",
                             "-sample_fmt", "s16", "-t", "1201.000", str(working)]
    assert all(call[2] is cancel and call[1] == 60 for call in fake.calls)
    assert isinstance(result, IngestResult)
    assert result.path == working and result.duration_ms == 2000 and result.media_kind == "audio"
    assert result.technical["format_name"] == "mp3" and result.technical["duration_ms"] == 2000
    assert result.technical["audio"] == {"codec_name": "mp3", "sample_rate": 48000, "channels": 1, "channel_layout": "mono"}
    assert "tags" not in json.dumps(result.technical) and "private tag" not in json.dumps(result.technical)


def test_duration_is_checked_before_full_decode(source, tmp_path, monkeypatch):
    fake = FakeRun(probe_json(duration="1300.5"))
    with pytest.raises(StageError) as info:
        run_ingest(source, tmp_path, fake, monkeypatch)
    assert (info.value.code, info.value.retryable) == ("duration_exceeded", False)
    assert len(fake.calls) == 1  # ffmpeg never ran


def test_decoded_pcm_duration_is_authoritative(source, tmp_path, monkeypatch):
    # The container claims 2 s but the decoder produced 305 s of PCM (VBR MP3 without a Xing header).
    result = run_ingest(source, tmp_path, FakeRun(probe_json(duration="2.0"), working_probe(samples=305 * 44100)), monkeypatch)
    assert result.duration_ms == 305_000 and result.technical["duration_ms"] == 305_000


def test_decoded_duration_over_limit_is_rejected(source, tmp_path, monkeypatch):
    fake = FakeRun(probe_json(duration="2.0"), working_probe(samples=61 * 44100))
    with pytest.raises(StageError) as info:
        run_ingest(source, tmp_path, fake, monkeypatch, max_duration_ms=60_000)
    assert (info.value.code, info.value.retryable) == ("duration_exceeded", False)
    assert fake.calls[1][0][-3:-1] == ["-t", "61.000"]


def test_exact_limit_is_accepted(source, tmp_path, monkeypatch):
    result = run_ingest(source, tmp_path, FakeRun(probe_json(duration="60.0"), working_probe(samples=60 * 44100)), monkeypatch,
                        max_duration_ms=60_000)
    assert result.duration_ms == 60_000


@pytest.mark.parametrize("samples,ms", [(1, 0), (22, 0), (23, 1), (44100, 1000), (44122, 1000), (44123, 1001)])
def test_pcm_duration_rounds_half_up_to_milliseconds(source, tmp_path, monkeypatch, samples, ms):
    fake = FakeRun(probe_json(duration="2.0"), working_probe(samples=samples))
    if ms == 0:
        with pytest.raises(StageError) as info:
            run_ingest(source, tmp_path, fake, monkeypatch)
        assert info.value.code == "invalid_duration"
    else:
        assert run_ingest(source, tmp_path, fake, monkeypatch).duration_ms == ms


@pytest.mark.parametrize("stream", [{"time_base": "1/48000"}, {"duration_ts": None}, {"duration_ts": "x"}, {"duration_ts": -5}])
def test_unexpected_pcm_timing_is_invalid_output(source, tmp_path, monkeypatch, stream):
    body = working_probe()
    body["streams"][0].update(stream)
    with pytest.raises(StageError) as info:
        run_ingest(source, tmp_path, FakeRun(probe_json(), body), monkeypatch)
    assert info.value.code == "invalid_output"


def test_job_limit_can_tighten_duration(source, tmp_path, monkeypatch):
    with pytest.raises(StageError) as info:
        run_ingest(source, tmp_path, FakeRun(probe_json(duration="3.0")), monkeypatch, max_duration_ms=2500)
    assert info.value.code == "duration_exceeded"


def test_missing_audio_stream_is_nonretryable(source, tmp_path, monkeypatch):
    streams = [{"codec_type": "video", "codec_name": "h264", "width": 640, "height": 360}]
    with pytest.raises(StageError) as info:
        run_ingest(source, tmp_path, FakeRun(probe_json(streams=streams)), monkeypatch)
    assert (info.value.code, info.value.retryable) == ("missing_audio", False)


@pytest.mark.parametrize("duration", ["0", "-1", "N/A", None, "nan"])
def test_unknown_or_nonpositive_duration_is_rejected(source, tmp_path, monkeypatch, duration):
    body = probe_json()
    body["format"]["duration"] = duration
    body["streams"][0]["duration"] = duration
    with pytest.raises(StageError) as info:
        run_ingest(source, tmp_path, FakeRun(body), monkeypatch)
    assert (info.value.code, info.value.retryable) == ("invalid_duration", False)


def test_video_with_audio_is_video_media_kind(source, tmp_path, monkeypatch):
    streams = [{"codec_type": "video", "codec_name": "h264", "width": 1280, "height": 720},
               {"codec_type": "audio", "codec_name": "aac", "sample_rate": "44100", "channels": 2}]
    result = run_ingest(source, tmp_path, FakeRun(probe_json(streams=streams)), monkeypatch)
    assert result.media_kind == "video"
    assert result.technical["video"] == {"codec_name": "h264", "width": 1280, "height": 720}


def test_cover_art_does_not_make_audio_a_video(source, tmp_path, monkeypatch):
    streams = [{"codec_type": "audio", "codec_name": "mp3", "sample_rate": "44100", "channels": 2},
               {"codec_type": "video", "codec_name": "mjpeg", "disposition": {"attached_pic": 1}}]
    assert run_ingest(source, tmp_path, FakeRun(probe_json(streams=streams)), monkeypatch).media_kind == "audio"


def test_invalid_ffprobe_json_is_nonretryable(source, tmp_path, monkeypatch):
    for body in (b"not json", b"[1,2]", json.dumps({"streams": "x"}).encode()):
        with pytest.raises(StageError) as info:
            run_ingest(source, tmp_path, FakeRun(body), monkeypatch)
        assert (info.value.code, info.value.retryable) == ("invalid_probe", False)


def test_corrupt_media_is_nonretryable(source, tmp_path, monkeypatch):
    fake = FakeRun(probe_json(), probe_error=StageError("unsupported_media", "ffprobe exited with status 1", False))
    with pytest.raises(StageError) as info:
        run_ingest(source, tmp_path, fake, monkeypatch)
    assert (info.value.code, info.value.retryable) == ("unsupported_media", False)


def test_probe_and_decode_use_media_failure_codes(source, tmp_path, monkeypatch):
    fake = FakeRun(probe_json(), ffmpeg_error=StageError("decode_failed", "ffmpeg exited with status 1", False))
    with pytest.raises(StageError):
        run_ingest(source, tmp_path, fake, monkeypatch)
    assert fake.calls[0][3]["failure_code"] == "unsupported_media"
    assert fake.calls[1][3]["failure_code"] == "decode_failed"


def test_timeout_stays_retryable(source, tmp_path, monkeypatch):
    fake = FakeRun(probe_json(), ffmpeg_error=StageError("process_timeout", "ffmpeg timed out", True))
    with pytest.raises(StageError) as info:
        run_ingest(source, tmp_path, fake, monkeypatch)
    assert info.value.retryable is True


def test_oversized_source_is_rejected_before_probe(source, tmp_path, monkeypatch):
    fake = FakeRun(probe_json())
    with pytest.raises(StageError) as info:
        run_ingest(source, tmp_path, fake, monkeypatch, max_source_bytes=10)
    assert (info.value.code, info.value.retryable) == ("source_too_large", False)
    assert fake.calls == []


def test_normalized_output_is_verified(source, tmp_path, monkeypatch):
    bad = {"streams": [{"codec_type": "audio", "codec_name": "pcm_s16le", "sample_rate": "48000", "channels": 2}],
           "format": {"duration": "2.0"}}
    with pytest.raises(StageError) as info:
        run_ingest(source, tmp_path, FakeRun(probe_json(), working_probe=bad), monkeypatch)
    assert (info.value.code, info.value.retryable) == ("invalid_output", False)


# ---- real FFmpeg smoke (fast; skipped without FFmpeg) ----

needs_ffmpeg = pytest.mark.skipif(shutil.which("ffmpeg") is None or shutil.which("ffprobe") is None, reason="FFmpeg not installed")


@needs_ffmpeg
def test_real_ffmpeg_ingests_two_second_tone(tmp_path):
    tone = tmp_path / "tone.mp3"
    subprocess.run(["ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=2:sample_rate=48000",
                    "-ac", "1", str(tone)], check=True, timeout=60)
    result = ingest(tone, tmp_path / "work", max_duration_ms=MAX_MS, max_source_bytes=1 << 24, timeout=120, cancel_event=None)
    assert result.media_kind == "audio"
    assert abs(result.duration_ms - 2000) <= 60  # mp3 framing pads a little
    probe = json.loads(subprocess.run(["ffprobe", "-v", "error", "-show_streams", "-of", "json", str(result.path)],
                                      check=True, capture_output=True, timeout=60).stdout)
    stream = probe["streams"][0]
    assert (stream["codec_name"], stream["sample_rate"], stream["channels"]) == ("pcm_s16le", "44100", 2)
    assert abs(float(stream["duration"]) - 2.0) < 0.07


def _has_lame():
    if shutil.which("ffmpeg") is None:
        return False
    out = subprocess.run(["ffmpeg", "-hide_banner", "-encoders"], capture_output=True, timeout=60).stdout
    return b"libmp3lame" in out


needs_lame = pytest.mark.skipif(not _has_lame(), reason="FFmpeg without libmp3lame")


def _lying_vbr_mp3(tmp_path):
    """5 s at 320 kb/s then 300 s at 32 kb/s, no Xing header: FFprobe estimates about 35 s."""
    parts = []
    for name, seconds, rate in (("a.mp3", 5, "320k"), ("b.mp3", 300, "32k")):
        path = tmp_path / name
        subprocess.run(["ffmpeg", "-nostdin", "-v", "error", "-y", "-f", "lavfi", "-i", f"sine=frequency=440:duration={seconds}",
                        "-c:a", "libmp3lame", "-b:a", rate, "-write_xing", "0", str(path)], check=True, timeout=120)
        parts.append(path.read_bytes())
    lying = tmp_path / "lying.mp3"
    lying.write_bytes(b"".join(parts))
    header = ffmpeg.duration_ms(ffmpeg.probe(lying, timeout=60, cancel_event=None))
    assert 30_000 < header < 40_000, header  # the misleading container estimate this test relies on
    return lying, header


@needs_lame
def test_real_vbr_mp3_over_limit_is_rejected_despite_short_header(tmp_path):
    lying, header = _lying_vbr_mp3(tmp_path)
    limit = 60_000  # header estimate passes, decoded audio (305 s) does not
    assert header < limit
    with pytest.raises(StageError) as info:
        ingest(lying, tmp_path / "work", max_duration_ms=limit, max_source_bytes=1 << 24, timeout=120, cancel_event=None)
    assert (info.value.code, info.value.retryable) == ("duration_exceeded", False)
    working = tmp_path / "work" / "working.wav"
    # decode was capped at limit + 1 s: 61 s of 44.1 kHz stereo s16 plus a WAV header
    assert working.stat().st_size <= 61 * 44100 * 4 + 1024


@needs_lame
def test_real_vbr_mp3_under_limit_returns_decoded_duration(tmp_path):
    lying, header = _lying_vbr_mp3(tmp_path)
    result = ingest(lying, tmp_path / "work", max_duration_ms=400_000, max_source_bytes=1 << 24, timeout=120, cancel_event=None)
    assert abs(result.duration_ms - 305_000) <= 100, result.duration_ms
    assert result.technical["duration_ms"] == result.duration_ms
    assert abs(result.duration_ms - header) > 200_000


@needs_ffmpeg
def test_real_ffmpeg_rejects_corrupt_media(tmp_path):
    junk = tmp_path / "junk.mp3"
    junk.write_bytes(b"this is not media" * 100)
    with pytest.raises(StageError) as info:
        ingest(junk, tmp_path / "work", max_duration_ms=MAX_MS, max_source_bytes=1 << 24, timeout=60, cancel_event=None)
    assert info.value.retryable is False
    assert info.value.code in {"unsupported_media", "missing_audio", "invalid_duration"}
