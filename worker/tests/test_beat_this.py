import json
import threading
from pathlib import Path

import pytest

from karaoke_worker.adapters import beat_this
from karaoke_worker.adapters.base import StageError


@pytest.fixture
def installed(monkeypatch, tmp_path):
    ckpt = tmp_path / "final0.ckpt"
    ckpt.write_bytes(b"x")
    monkeypatch.setattr(beat_this, "version", lambda: "1.1.0")
    monkeypatch.setattr(beat_this, "ensure_checkpoint", lambda cache_dir, **kw: ckpt)
    return ckpt


def fake_inference(payload):
    def run(command, timeout, cancel_event, **kwargs):
        Path(command[-1]).write_text(json.dumps(payload), encoding="utf-8")
    return run


def test_track_returns_sorted_unique_beats_in_ms(tmp_path, monkeypatch, installed):
    monkeypatch.setattr(beat_this, "run_bounded", fake_inference({"beats": [1.0, 0.5, 0.5, 9.9], "downbeats": [0.5]}))
    wav = tmp_path / "working.wav"
    wav.write_bytes(b"RIFF")
    result = beat_this.track(wav, tmp_path / "bt", tmp_path / "cache", duration_ms=2000)
    assert result.beats_ms == [500, 1000]  # 9.9 s is past the audio end
    assert result.downbeats_ms == [500]


def test_track_requires_the_package(tmp_path, monkeypatch):
    monkeypatch.setattr(beat_this, "version", lambda: None)
    with pytest.raises(StageError) as err:
        beat_this.track(tmp_path / "w.wav", tmp_path / "bt", tmp_path / "c", duration_ms=1000)
    assert err.value.code == "model_unavailable"


@pytest.mark.parametrize("payload", [{"beats": "x", "downbeats": []}, {"beats": [float("nan")], "downbeats": []}, {"beats": [-1], "downbeats": []}, []])
def test_track_rejects_malformed_output(tmp_path, monkeypatch, installed, payload):
    monkeypatch.setattr(beat_this, "run_bounded", fake_inference(payload))
    with pytest.raises(StageError) as err:
        beat_this.track(tmp_path / "w.wav", tmp_path / "bt", tmp_path / "c", duration_ms=1000)
    assert err.value.code == "invalid_output"


def test_ensure_checkpoint_uses_pinned_url_sha_and_path(tmp_path, monkeypatch):
    seen = {}

    def fake_ensure(url, sha, path, **kwargs):
        seen.update(url=url, sha=sha, path=path, kwargs=kwargs)
        return path

    monkeypatch.setattr(beat_this.pinned_file, "ensure", fake_ensure)
    result = beat_this.ensure_checkpoint(tmp_path)
    assert seen["url"] == beat_this.CHECKPOINT_URL
    assert seen["sha"] == beat_this.CHECKPOINT_SHA256
    assert seen["path"] == tmp_path / beat_this.CHECKPOINT_SHA256 / "final0.ckpt" == result
    assert seen["kwargs"] == {"what": "Beat This! checkpoint", "timeout": 300.0, "cancel_event": None}


def test_ensure_checkpoint_forwards_timeout_and_cancel(tmp_path, monkeypatch):
    seen = {}
    monkeypatch.setattr(beat_this.pinned_file, "ensure", lambda url, sha, path, **kw: seen.update(kw) or path)
    cancel = threading.Event()
    beat_this.ensure_checkpoint(tmp_path, timeout=7.0, cancel_event=cancel)
    assert seen["timeout"] == 7.0 and seen["cancel_event"] is cancel


def test_provenance_records_sha_and_no_dbn(monkeypatch):
    monkeypatch.setattr(beat_this, "version", lambda: "1.1.0")
    info = beat_this.provenance()
    assert info["checkpoint_sha256"] == beat_this.CHECKPOINT_SHA256
    assert info["dbn"] is False and info["device"] == "cpu" and info["beat_this"] == "1.1.0"


def test_subprocess_command_and_environment(tmp_path, monkeypatch, installed):
    seen = {}

    def run(command, timeout, cancel_event, **kwargs):
        seen.update(command=command, kwargs=kwargs)
        Path(command[-1]).write_text(json.dumps({"beats": [], "downbeats": []}), encoding="utf-8")

    monkeypatch.setattr(beat_this, "run_bounded", run)
    wav = tmp_path / "working.wav"
    beat_this.track(wav, tmp_path / "bt", tmp_path / "cache", duration_ms=1000)
    assert seen["command"][-3:] == [str(installed.resolve()), str(wav.resolve()), str(tmp_path / "bt" / "beats.json")]
    assert seen["command"][1:4] == ["-P", "-m", "karaoke_worker.adapters.beat_this_inference"]
    assert seen["kwargs"]["env"]["CUDA_VISIBLE_DEVICES"] == "-1"
    assert seen["kwargs"]["failure_code"] == "beat_tracking_failed"


def test_stale_output_is_not_mistaken_for_fresh(tmp_path, monkeypatch, installed):
    out = tmp_path / "bt"
    out.mkdir()
    (out / "beats.json").write_text(json.dumps({"beats": [0.5], "downbeats": [0.5]}), encoding="utf-8")
    monkeypatch.setattr(beat_this, "run_bounded", lambda *a, **k: None)  # writes nothing
    with pytest.raises(StageError) as err:
        beat_this.track(tmp_path / "w.wav", out, tmp_path / "c", duration_ms=1000)
    assert err.value.code == "invalid_output"


def test_symlinked_beats_file_is_rejected(tmp_path, monkeypatch, installed):
    target = tmp_path / "real.json"
    target.write_text(json.dumps({"beats": [], "downbeats": []}), encoding="utf-8")

    def run(command, timeout, cancel_event, **kwargs):
        try:
            Path(command[-1]).symlink_to(target)
        except OSError:
            pytest.skip("symlinks not permitted")

    monkeypatch.setattr(beat_this, "run_bounded", run)
    with pytest.raises(StageError) as err:
        beat_this.track(tmp_path / "w.wav", tmp_path / "bt", tmp_path / "c", duration_ms=1000)
    assert err.value.code == "invalid_output"


def test_undeletable_stale_output_is_a_workspace_error(tmp_path, monkeypatch, installed):
    out = tmp_path / "bt"
    out.mkdir()
    (out / "beats.json").write_text("{}", encoding="utf-8")
    monkeypatch.setattr(Path, "unlink", lambda self, missing_ok=False: (_ for _ in ()).throw(PermissionError()))
    monkeypatch.setattr(beat_this, "run_bounded", lambda *a, **k: pytest.fail("must not run"))
    with pytest.raises(StageError) as err:
        beat_this.track(tmp_path / "w.wav", out, tmp_path / "c", duration_ms=1000)
    assert err.value.code == "invalid_input"
