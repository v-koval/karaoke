import struct
import subprocess
import threading

import pytest

from karaoke_worker.adapters import fluidsynth
from karaoke_worker.adapters.base import StageError


def sf2_bytes() -> bytes:
    def chunk(cid: bytes, body: bytes) -> bytes:
        return cid + struct.pack("<I", len(body)) + body + (b"\0" if len(body) % 2 else b"")

    def lst(kind: bytes, body: bytes) -> bytes:
        return chunk(b"LIST", kind + body)

    body = b"sfbk" + lst(b"INFO", chunk(b"ifil", b"\x02\x00\x01\x00")) + lst(b"sdta", b"") + lst(b"pdta", b"")
    return b"RIFF" + struct.pack("<I", len(body)) + body


@pytest.fixture
def files(tmp_path):
    sf2 = tmp_path / "font.sf2"
    sf2.write_bytes(sf2_bytes())
    mid = tmp_path / "score.mid"
    mid.write_bytes(b"MThd\x00\x00\x00\x06\x00\x01\x00\x01\x01\xe0")
    return sf2, mid, tmp_path / "out.wav"


def test_render_runs_exact_fluidsynth_command_without_shell(files, monkeypatch):
    sf2, mid, out = files
    calls = []
    cancel = threading.Event()

    def fake_run(command, timeout, cancel_event, **kw):
        calls.append((command, timeout, cancel_event, kw))
        out.write_bytes(b"RIFF....WAVE")
        return subprocess.CompletedProcess(command, 0, b"", b"")

    monkeypatch.setattr("karaoke_worker.adapters.fluidsynth.run_bounded", fake_run)
    assert fluidsynth.render(mid, sf2, out, timeout=12.5, cancel_event=cancel) == out
    command, timeout, event, kw = calls[0]
    assert command == ["fluidsynth", "-ni", "-F", str(out), "-r", "44100", str(sf2), str(mid)]
    assert timeout == 12.5 and event is cancel
    assert kw.get("failure_code") == "render_failed"


def test_missing_soundfont_is_not_retryable(files, monkeypatch):
    _, mid, out = files
    monkeypatch.setattr("karaoke_worker.adapters.fluidsynth.run_bounded", lambda *a, **k: pytest.fail("must not run"))
    with pytest.raises(StageError) as err:
        fluidsynth.render(mid, out.parent / "missing.sf2", out, timeout=1, cancel_event=None)
    assert err.value.code == "soundfont_missing" and err.value.retryable is False


@pytest.mark.parametrize("data", [b"", b"RIFF\x04\x00\x00\x00WAVE", b"not a soundfont at all", sf2_bytes()[:-2]])
def test_invalid_soundfont_is_not_retryable(files, data):
    sf2, mid, out = files
    sf2.write_bytes(data)
    with pytest.raises(StageError) as err:
        fluidsynth.check_soundfont(sf2)
    assert err.value.code == "soundfont_invalid" and err.value.retryable is False


def test_valid_soundfont_structure_passes(files):
    fluidsynth.check_soundfont(files[0])


def test_missing_output_is_render_failure(files, monkeypatch):
    sf2, mid, out = files
    monkeypatch.setattr("karaoke_worker.adapters.fluidsynth.run_bounded",
                        lambda command, timeout, cancel_event, **kw: subprocess.CompletedProcess(command, 0, b"", b""))
    with pytest.raises(StageError) as err:
        fluidsynth.render(mid, sf2, out, timeout=1, cancel_event=None)
    assert err.value.code == "render_failed"


def test_timeout_and_cancel_are_bounded(files):
    sf2, mid, out = files
    cancel = threading.Event()
    cancel.set()
    # A real long-running process stands in for FluidSynth via the same runner.
    import sys
    from karaoke_worker.adapters.base import run_bounded
    with pytest.raises(StageError) as err:
        run_bounded([sys.executable, "-c", "import time; time.sleep(30)"], 10, cancel)
    assert err.value.code == "process_cancelled" and err.value.retryable


def test_version_parses_runtime_version(monkeypatch):
    out = b"FluidSynth runtime version 2.3.1\nCopyright (C) 2000-2022 Peter Hanappe and others.\n"
    monkeypatch.setattr("karaoke_worker.adapters.fluidsynth.run_bounded",
                        lambda command, timeout, cancel_event=None, **kw: subprocess.CompletedProcess(command, 0, out, b""))
    assert fluidsynth.version() == "2.3.1"
