from pathlib import Path

import pytest

from karaoke_worker import original, package
from karaoke_worker.adapters.base import StageError


def test_decode_command_maps_first_audio_stream_to_exact_length_pcm():
    cmd = original.decode_command(Path("src.mp4"), Path("out.wav"), duration_ms=4000)
    assert cmd[:4] == ["ffmpeg", "-nostdin", "-y", "-i"]
    assert cmd[cmd.index("-map") + 1] == "0:a:0"
    assert "-vn" in cmd
    af = cmd[cmd.index("-af") + 1]
    frames = package.frames_for(4000)
    assert f"apad=whole_len={frames}" in af and f"atrim=end_sample={frames}" in af
    assert cmd[cmd.index("-c:a") + 1] == "pcm_s16le" and cmd[-1] == "out.wav"


def test_has_audio():
    assert original.has_audio({"streams": [{"codec_type": "video"}, {"codec_type": "audio"}]})
    assert not original.has_audio({"streams": [{"codec_type": "video"}]})


def test_decode_checks_duration(monkeypatch, tmp_path):
    monkeypatch.setattr(original, "run_bounded", lambda cmd, *a, **k: Path(cmd[-1]).write_bytes(b"RIFF"))
    monkeypatch.setattr(original.ffmpeg, "probe", lambda *a, **k: {})
    monkeypatch.setattr(original.ffmpeg, "decoded_duration_ms", lambda body: 3990)
    with pytest.raises(StageError) as err:
        original.decode_wav(tmp_path / "src", tmp_path / "o.wav", duration_ms=4000, timeout=5, cancel_event=None)
    assert err.value.code == "duration_drift"


TIMING_OPTIONS = {"-ss", "-sseof", "-itsoffset", "-copyts", "-start_at_zero", "-to", "-async", "-vsync", "-fps_mode"}


def test_decode_selects_and_times_the_audio_exactly_like_ingest(monkeypatch, tmp_path):
    # The production timeline is the ingest WAV: its first sample is the first decoded
    # sample of the source's first audio stream (stream start_time is not honoured,
    # so an audio track starting after the picture loses that lead-in in both).
    # The original must decode the same way to line up with captions and the backing track.
    from karaoke_worker.adapters import ffmpeg

    calls = []

    def fake_run(cmd, *a, **k):
        calls.append(cmd)
        Path(cmd[-1]).write_bytes(b"RIFF")

    monkeypatch.setattr(ffmpeg, "run_bounded", fake_run)
    monkeypatch.setattr(ffmpeg, "probe", lambda *a, **k: {"streams": [{"codec_type": "audio"}], "format": {"duration": "4"}})
    monkeypatch.setattr(ffmpeg, "decoded_duration_ms", lambda body: 4000)
    src = tmp_path / "src.mp4"
    src.write_bytes(b"x")
    ffmpeg.ingest(src, tmp_path / "work", max_duration_ms=10_000, max_source_bytes=1 << 20, timeout=5, cancel_event=None)
    ingest_cmd = calls[-1]
    decode_cmd = original.decode_command(src, tmp_path / "o.wav", duration_ms=4000)

    shared = ffmpeg.audio_input_args(src)
    assert shared == ["-i", str(src), "-map", "0:a:0"]
    for cmd in (ingest_cmd, decode_cmd):
        i = cmd.index("-i")
        assert cmd[i:i + len(shared)] == shared
        assert cmd.count("-i") == 1 and cmd.count("-map") == 1
        assert not TIMING_OPTIONS & set(cmd)
        assert "async" not in " ".join(cmd)
    # The original's filters only count samples (pad/trim to the production length), never timestamps.
    af = decode_cmd[decode_cmd.index("-af") + 1]
    assert "asetpts" not in af and "adelay" not in af and "start=" not in af
