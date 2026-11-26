"""scripts/generate_fixtures.py: wave/math melody, FFmpeg speech+melody mix."""

from __future__ import annotations

import importlib.util
import math
import os
import shutil
import subprocess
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


def test_container_espeak_needs_no_writable_host_mount(tmp_path, monkeypatch):
    """The fallback must work for a non-root container user and a private
    (0700) host temp dir on Linux: text goes in on stdin, WAV comes back on
    stdout, and nothing on the host is mounted."""
    g = load()
    calls = []

    def fake_run(cmd, **kwargs):
        calls.append((cmd, kwargs))

        class Done:
            stdout = (tmp_path / "x.wav").read_bytes()
        return Done()

    sine_wav(tmp_path / "x.wav", 0.5)
    monkeypatch.setattr(g.subprocess, "run", fake_run)
    out = g.speak("Привет, мир", "ru", tmp_path, None, "some-image:tag")
    (cmd, kwargs), = calls
    assert cmd[:2] == ["docker", "run"] and "--rm" in cmd and "-i" in cmd and cmd[cmd.index("--network") + 1] == "none"
    assert "-v" not in cmd[:cmd.index("some-image:tag")] and "--volume" not in cmd and "--mount" not in cmd
    assert kwargs["input"] == "Привет, мир".encode("utf-8") and kwargs["check"] is True and kwargs["capture_output"] is True
    assert out.read_bytes() == (tmp_path / "x.wav").read_bytes()


def test_local_espeak_reads_text_from_stdin(tmp_path, monkeypatch):
    g = load()
    calls = []

    def fake_run(cmd, **kwargs):
        calls.append((cmd, kwargs))
        Path(cmd[cmd.index("-w") + 1]).write_bytes((tmp_path / "x.wav").read_bytes())

    sine_wav(tmp_path / "x.wav", 0.5)
    monkeypatch.setattr(g.subprocess, "run", fake_run)
    out = g.speak("Hello", "en-us", tmp_path, "/usr/bin/espeak-ng", "unused")
    (cmd, kwargs), = calls
    assert cmd[0] == "/usr/bin/espeak-ng" and "--stdin" in cmd and kwargs["input"] == b"Hello"
    assert out.read_bytes() == (tmp_path / "x.wav").read_bytes()


@pytest.mark.slow
def test_container_espeak_smoke(tmp_path):
    """Real container run (Linux container engine) of the fallback."""
    image = os.environ.get("KARAOKE_ESPEAK_IMAGE", "karaoke-worker:local")
    if not shutil.which("docker"):
        pytest.skip("docker not on PATH")
    probe = subprocess.run(["docker", "image", "inspect", image], capture_output=True)
    if probe.returncode != 0:
        pytest.skip(f"image {image} not built (set KARAOKE_ESPEAK_IMAGE)")
    g = load()
    private = tmp_path / "private"
    private.mkdir(mode=0o700)
    out = g.speak("We sing together.", "en-us", private, None, image)
    with wave.open(str(out), "rb") as w:
        assert w.getnchannels() == 1 and w.getsampwidth() == 2 and w.getnframes() / w.getframerate() > 0.5
