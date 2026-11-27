import hashlib
import threading
from pathlib import Path

import httpx
import pytest

from karaoke_worker.adapters import mr_mt3
from karaoke_worker.adapters.base import StageError


def test_existing_checkpoint_is_rehashed_and_reused(tmp_path):
    monkeypatch_hash = hashlib.sha256(b"weights").hexdigest()
    original = mr_mt3.CHECKPOINT_SHA256
    mr_mt3.CHECKPOINT_SHA256 = monkeypatch_hash
    try:
        path = mr_mt3.checkpoint_path(tmp_path)
        path.parent.mkdir(parents=True)
        path.write_bytes(b"weights")
        assert mr_mt3.ensure_checkpoint(tmp_path) == path
    finally:
        mr_mt3.CHECKPOINT_SHA256 = original


def test_corrupt_cache_is_deleted_and_never_used(tmp_path):
    path = mr_mt3.checkpoint_path(tmp_path)
    path.parent.mkdir(parents=True)
    path.write_bytes(b"corrupt")
    with pytest.raises(StageError) as error:
        mr_mt3.ensure_checkpoint(tmp_path)
    assert (error.value.code, error.value.retryable) == ("model_integrity", False)
    assert not path.exists()


def test_download_is_atomic_and_hash_checked(tmp_path, monkeypatch):
    payload = b"verified-weights"
    monkeypatch.setattr(mr_mt3, "CHECKPOINT_SHA256", hashlib.sha256(payload).hexdigest())
    def stream(*args, **kwargs):
        class Response:
            def raise_for_status(self):
                return None
            def iter_bytes(self, *args):
                yield payload[:4]
                yield payload[4:]
        class Stream:
            def __enter__(self):
                return Response()
            def __exit__(self, *args):
                return False
        return Stream()
    monkeypatch.setattr(mr_mt3.httpx, "stream", stream)
    path = mr_mt3.ensure_checkpoint(tmp_path)
    assert path.read_bytes() == payload
    assert list(path.parent.glob("*.tmp")) == []


def test_network_failure_is_retryable_and_leaves_no_partial_file(tmp_path, monkeypatch):
    def stream(*args, **kwargs):
        raise httpx.ConnectError("offline")
    monkeypatch.setattr(mr_mt3.httpx, "stream", stream)
    with pytest.raises(StageError) as error:
        mr_mt3.ensure_checkpoint(tmp_path)
    assert (error.value.code, error.value.retryable) == ("model_download_failed", True)
    assert not mr_mt3.checkpoint_path(tmp_path).exists()


def test_download_honours_cancellation(tmp_path, monkeypatch):
    cancelled = threading.Event()
    cancelled.set()
    with pytest.raises(StageError) as error:
        mr_mt3.ensure_checkpoint(tmp_path, cancel_event=cancelled)
    assert error.value.code == "process_cancelled"
