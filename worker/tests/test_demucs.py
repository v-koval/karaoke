import json
import os
import shutil
import subprocess
import sys
import time
from pathlib import Path

import pytest

from karaoke_worker.adapters.base import StageError
from karaoke_worker.adapters.demucs import STEMS, separate
from karaoke_worker.adapters import demucs


def test_demucs_cpu_command(tmp_path, monkeypatch):
    source = tmp_path / "source.wav"
    source.write_bytes(b"test")
    calls = []

    def fake_run(command, timeout, cancel_event):
        calls.append(command)
        stem_dir = tmp_path / "out" / "htdemucs" / "source"
        stem_dir.mkdir(parents=True)
        for name in ("vocals", "drums", "bass", "other"):
            (stem_dir / f"{name}.wav").write_bytes(b"RIFF")
        return subprocess.CompletedProcess(command, 0, b"", b"")

    monkeypatch.setattr("karaoke_worker.adapters.demucs.run_bounded", fake_run)
    separate(source, tmp_path / "out", model="htdemucs")
    assert calls[0][:3] == [sys.executable, "-m", "demucs"]
    assert "--device" in calls[0] and "cpu" in calls[0]
    assert calls[0][calls[0].index("-n") + 1] == "htdemucs"


def fake_demucs(tmp_path, stems=STEMS, content=b"RIFF", model="htdemucs", calls=None):
    def run(command, timeout, cancel_event, **kw):
        if calls is not None:
            calls.append((command, timeout, cancel_event, kw))
        stem_dir = tmp_path / "out" / model / "source"
        stem_dir.mkdir(parents=True, exist_ok=True)
        for name in stems:
            (stem_dir / f"{name}.wav").write_bytes(content)
        return subprocess.CompletedProcess(command, 0, b"", b"")

    return run


@pytest.fixture
def source(tmp_path):
    p = tmp_path / "source.wav"
    p.write_bytes(b"RIFF")
    return p


def test_returns_exactly_four_stems_inside_output(tmp_path, source, monkeypatch):
    calls = []
    monkeypatch.setattr("karaoke_worker.adapters.demucs.run_bounded", fake_demucs(tmp_path, calls=calls))
    stems = separate(source, tmp_path / "out", model="htdemucs", timeout=99, cancel_event="evt")
    assert set(stems) == {"vocals", "drums", "bass", "other"}
    for name, path in stems.items():
        assert path == (tmp_path / "out" / "htdemucs" / "source" / f"{name}.wav").resolve()
    command, timeout, cancel, kw = calls[0]
    assert command == [sys.executable, "-m", "demucs", "-n", "htdemucs", "--device", "cpu", "-o", str(tmp_path / "out"), str(source)]
    assert (timeout, cancel, kw) == (99, "evt", {})


def test_nonzero_demucs_exit_is_a_nonretryable_separation_failure(tmp_path, source, monkeypatch):
    def run(command, timeout, cancel_event):
        raise StageError("process_failed", "python exited with status 1", False)

    monkeypatch.setattr("karaoke_worker.adapters.demucs.run_bounded", run)
    with pytest.raises(StageError) as info:
        separate(source, tmp_path / "out")
    assert (info.value.code, info.value.retryable) == ("separation_failed", False)


def test_missing_stem_is_rejected(tmp_path, source, monkeypatch):
    monkeypatch.setattr("karaoke_worker.adapters.demucs.run_bounded", fake_demucs(tmp_path, stems=("vocals", "drums", "bass")))
    with pytest.raises(StageError) as info:
        separate(source, tmp_path / "out")
    assert (info.value.code, info.value.retryable) == ("invalid_output", False)


def test_empty_stem_is_rejected(tmp_path, source, monkeypatch):
    monkeypatch.setattr("karaoke_worker.adapters.demucs.run_bounded", fake_demucs(tmp_path, content=b""))
    with pytest.raises(StageError) as info:
        separate(source, tmp_path / "out")
    assert info.value.code == "invalid_output"


def test_stem_escaping_the_workspace_is_rejected(tmp_path, source, monkeypatch):
    outside = tmp_path / "outside.wav"
    outside.write_bytes(b"RIFF")

    def run(command, timeout, cancel_event, **kw):
        stem_dir = tmp_path / "out" / "htdemucs" / "source"
        stem_dir.mkdir(parents=True)
        for name in ("drums", "bass", "other"):
            (stem_dir / f"{name}.wav").write_bytes(b"RIFF")
        try:
            os.symlink(outside, stem_dir / "vocals.wav")
        except (OSError, NotImplementedError):
            pytest.skip("symlinks not permitted here")
        return subprocess.CompletedProcess(command, 0, b"", b"")

    monkeypatch.setattr("karaoke_worker.adapters.demucs.run_bounded", run)
    with pytest.raises(StageError) as info:
        separate(source, tmp_path / "out")
    assert info.value.code == "invalid_output"


@pytest.mark.parametrize("model", ["../evil", "", "a b", "x" * 80, "-n"])
def test_model_name_is_validated(tmp_path, source, model):
    with pytest.raises(StageError) as info:
        separate(source, tmp_path / "out", model=model)
    assert (info.value.code, info.value.retryable) == ("invalid_parameter", False)


def test_process_failure_propagates(tmp_path, source, monkeypatch):
    def run(command, timeout, cancel_event, **kw):
        raise StageError("process_timeout", "demucs timed out", True)

    monkeypatch.setattr("karaoke_worker.adapters.demucs.run_bounded", run)
    with pytest.raises(StageError) as info:
        separate(source, tmp_path / "out")
    assert info.value.retryable is True


# ---- real CPU Demucs (slow) ----


def _duration(path):
    out = subprocess.run(["ffprobe", "-v", "error", "-show_streams", "-of", "json", str(path)], check=True, capture_output=True, timeout=60).stdout
    return float(json.loads(out)["streams"][0]["duration"])


@pytest.mark.slow
def test_real_demucs_separates_two_second_tone(tmp_path):
    pytest.importorskip("demucs")
    if shutil.which("ffmpeg") is None:
        pytest.skip("FFmpeg not installed")
    from karaoke_worker.adapters.ffmpeg import ingest

    tone = tmp_path / "tone.wav"
    subprocess.run(["ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=2", str(tone)], check=True, timeout=60)
    working = ingest(tone, tmp_path / "work", max_duration_ms=1_200_000, max_source_bytes=1 << 24, timeout=120, cancel_event=None).path
    started = time.monotonic()
    stems = separate(working, tmp_path / "stems", model="htdemucs", timeout=1800)
    print(f"demucs htdemucs cpu elapsed {time.monotonic() - started:.1f}s")
    assert set(stems) == set(STEMS)
    expected = _duration(working)
    for path in stems.values():
        assert path.stat().st_size > 44
        assert abs(_duration(path) - expected) <= 0.020


def test_six_stem_model_returns_piano_and_guitar(tmp_path, monkeypatch):
    src = tmp_path / "working.wav"
    src.write_bytes(b"RIFF")

    def fake_run(command, timeout, cancel_event, **kwargs):
        out = Path(command[command.index("-o") + 1]) / "htdemucs_6s" / "working"
        out.mkdir(parents=True)
        for name in demucs.SIX_STEMS:
            (out / f"{name}.wav").write_bytes(b"RIFF" + name.encode())

    monkeypatch.setattr(demucs, "run_bounded", fake_run)
    stems = demucs.separate(src, tmp_path / "stems", model="htdemucs_6s")
    assert list(stems) == ["vocals", "drums", "bass", "other", "piano", "guitar"]


def test_stems_for_defaults_to_four():
    assert demucs.stems_for("htdemucs") == ("vocals", "drums", "bass", "other")
    assert demucs.stems_for("htdemucs_6s") == demucs.SIX_STEMS == ("vocals", "drums", "bass", "other", "piano", "guitar")
