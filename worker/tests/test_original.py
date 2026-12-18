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
