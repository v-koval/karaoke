"""scripts/generate_fixtures.py: wave/math melody, FFmpeg speech+melody mix."""

from __future__ import annotations

import importlib.util
import math
import shutil
import wave
from pathlib import Path

import pytest

SCRIPT = Path(__file__).resolve().parents[2] / "scripts" / "generate_fixtures.py"


def load():
    spec = importlib.util.spec_from_file_location("generate_fixtures", SCRIPT)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def sine_wav(path: Path, seconds: float, rate: int = 22050) -> Path:
    """A stand-in for espeak-ng output (22.05 kHz mono 16-bit, like espeak)."""
    with wave.open(str(path), "wb") as w:
        w.setnchannels(1)
        w.setsampwidth(2)
        w.setframerate(rate)
        w.writeframes(b"".join(int(8000 * math.sin(2 * math.pi * 300 * i / rate)).to_bytes(2, "little", signed=True)
                               for i in range(int(seconds * rate))))
    return path


def test_mix_command_uses_ffmpeg_filters_with_deterministic_settings(tmp_path):
    g = load()
    cmd = g.mix_command("ffmpeg", tmp_path / "melody.wav", tmp_path / "speech.wav", tmp_path / "out.wav", speech_gain=1.5)
    graph = cmd[cmd.index("-filter_complex") + 1]
    assert "adelay=1000" in graph and "amix=inputs=2" in graph and "normalize=0" in graph and "volume=1.5" in graph
    assert "-bitexact" in cmd and cmd[cmd.index("-c:a") + 1] == "pcm_s16le" and cmd[cmd.index("-ar") + 1] == "44100"


@pytest.mark.skipif(not shutil.which("ffmpeg"), reason="ffmpeg not on PATH")
def test_ffmpeg_mix_is_deterministic_and_covers_the_speech(tmp_path):
    g = load()
    speech = sine_wav(tmp_path / "speech.wav", 2.3)
    outs = []
    for i in range(2):
        out = tmp_path / f"mix{i}.wav"
        seconds = g.mix_speech(speech, out, ffmpeg="ffmpeg", work=tmp_path)
        outs.append(out.read_bytes())
        with wave.open(str(out), "rb") as w:
            assert (w.getnchannels(), w.getsampwidth(), w.getframerate()) == (1, 2, 44100)
            assert abs(w.getnframes() / 44100 - seconds) < 0.01
    assert seconds >= 1.0 + 2.3 and seconds == 4.0 + 1.0  # whole 2 s melody bars + 1 s tail
    assert outs[0] == outs[1]
