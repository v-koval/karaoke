import hashlib
import os
import threading
from pathlib import Path

import httpx
import pytest

from karaoke_worker.adapters import mr_mt3
from karaoke_worker.adapters.base import StageError


def test_existing_checkpoint_is_rehashed_and_reused(tmp_path, monkeypatch):
    monkeypatch.setattr(mr_mt3, "CHECKPOINT_SHA256", hashlib.sha256(b"weights").hexdigest())
    path = mr_mt3.checkpoint_path(tmp_path)
    path.parent.mkdir(parents=True)
    path.write_bytes(b"weights")
    assert mr_mt3.ensure_checkpoint(tmp_path) == path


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
    path = mr_mt3.checkpoint_path(tmp_path)
    assert not path.exists()
    assert list(path.parent.glob("*.tmp")) == []


def test_download_honours_cancellation(tmp_path, monkeypatch):
    cancelled = threading.Event()
    cancelled.set()
    with pytest.raises(StageError) as error:
        mr_mt3.ensure_checkpoint(tmp_path, cancel_event=cancelled)
    assert error.value.code == "process_cancelled"


def _mock_payload_download(monkeypatch, payload, on_exit=None):
    calls = []

    def stream(*args, **kwargs):
        calls.append(kwargs)

        class Response:
            def raise_for_status(self):
                return None

            def iter_bytes(self, chunk_size):
                yield payload[:4]
                yield payload[4:]

        class Stream:
            def __enter__(self):
                return Response()

            def __exit__(self, *args):
                if on_exit is not None:
                    on_exit()
                return False

        return Stream()

    monkeypatch.setattr(mr_mt3.httpx, "stream", stream)
    return calls


@pytest.mark.parametrize(
    ("status", "code", "retryable"),
    [(404, "model_unavailable", False),
     (408, "model_download_failed", True),
     (429, "model_download_failed", True),
     (500, "model_download_failed", True)],
)
def test_http_status_errors_are_classified(tmp_path, monkeypatch, status, code, retryable):
    request = httpx.Request("GET", mr_mt3.CHECKPOINT_URL)
    response = httpx.Response(status, request=request)

    def stream(*args, **kwargs):
        raise httpx.HTTPStatusError("status", request=request, response=response)

    monkeypatch.setattr(mr_mt3.httpx, "stream", stream)
    with pytest.raises(StageError) as error:
        mr_mt3.ensure_checkpoint(tmp_path)
    assert (error.value.code, error.value.retryable) == (code, retryable)


def test_replace_failure_is_a_local_cache_error(tmp_path, monkeypatch):
    payload = b"verified-weights"
    monkeypatch.setattr(mr_mt3, "CHECKPOINT_SHA256", hashlib.sha256(payload).hexdigest())
    _mock_payload_download(monkeypatch, payload)

    def replace(*args):
        raise PermissionError("denied")

    monkeypatch.setattr(mr_mt3.os, "replace", replace)
    with pytest.raises(StageError) as error:
        mr_mt3.ensure_checkpoint(tmp_path)
    assert (error.value.code, error.value.retryable) == ("model_unavailable", False)
    path = mr_mt3.checkpoint_path(tmp_path)
    assert not path.exists()
    assert list(path.parent.glob("*.tmp")) == []


def test_existing_checkpoint_read_error_retains_file(tmp_path, monkeypatch):
    path = mr_mt3.checkpoint_path(tmp_path)
    path.parent.mkdir(parents=True)
    path.write_bytes(b"weights")

    def read_error(path):
        raise PermissionError("denied")

    monkeypatch.setattr(mr_mt3, "_sha256", read_error)
    with pytest.raises(StageError) as error:
        mr_mt3.ensure_checkpoint(tmp_path)
    assert (error.value.code, error.value.retryable) == ("model_unavailable", False)
    assert path.read_bytes() == b"weights"


def test_corrupt_checkpoint_deletion_failure_is_cache_error(tmp_path, monkeypatch):
    path = mr_mt3.checkpoint_path(tmp_path)
    path.parent.mkdir(parents=True)
    path.write_bytes(b"corrupt")
    original_unlink = Path.unlink

    def unlink(target, *args, **kwargs):
        if target == path:
            raise PermissionError("denied")
        return original_unlink(target, *args, **kwargs)

    monkeypatch.setattr(Path, "unlink", unlink)
    with pytest.raises(StageError) as error:
        mr_mt3.ensure_checkpoint(tmp_path)
    assert (error.value.code, error.value.retryable) == ("model_unavailable", False)
    assert path.read_bytes() == b"corrupt"


def test_stale_partial_cleanup_failure_is_cache_error(tmp_path, monkeypatch):
    path = mr_mt3.checkpoint_path(tmp_path)
    path.parent.mkdir(parents=True)
    partial = path.with_name(f".{path.name}.{os.getpid()}.tmp")
    partial.write_bytes(b"stale")
    original_unlink = Path.unlink

    def unlink(target, *args, **kwargs):
        if target == partial:
            raise PermissionError("denied")
        return original_unlink(target, *args, **kwargs)

    monkeypatch.setattr(Path, "unlink", unlink)
    with pytest.raises(StageError) as error:
        mr_mt3.ensure_checkpoint(tmp_path)
    assert (error.value.code, error.value.retryable) == ("model_unavailable", False)
    assert partial.read_bytes() == b"stale"


def test_midstream_cancellation_survives_partial_cleanup_failure(tmp_path, monkeypatch):
    cancelled = threading.Event()

    def stream(*args, **kwargs):
        class Response:
            def raise_for_status(self):
                return None

            def iter_bytes(self, chunk_size):
                yield b"partial"
                cancelled.set()
                yield b"rest"

        class Stream:
            def __enter__(self):
                return Response()

            def __exit__(self, *args):
                return False

        return Stream()

    monkeypatch.setattr(mr_mt3.httpx, "stream", stream)
    original_unlink = Path.unlink

    def unlink(target, *args, **kwargs):
        if target.name.endswith(".tmp") and target.exists():
            raise PermissionError("denied")
        return original_unlink(target, *args, **kwargs)

    monkeypatch.setattr(Path, "unlink", unlink)
    with pytest.raises(StageError) as error:
        mr_mt3.ensure_checkpoint(tmp_path, cancel_event=cancelled)
    assert error.value.code == "process_cancelled"
    path = mr_mt3.checkpoint_path(tmp_path)
    partial = path.with_name(f".{path.name}.{os.getpid()}.tmp")
    assert partial.exists()
    assert not path.exists()


@pytest.mark.parametrize("cancellation_point", ["stream_exit", "final_hash"])
def test_late_cancellation_prevents_replace(tmp_path, monkeypatch, cancellation_point):
    payload = b"verified-weights"
    monkeypatch.setattr(mr_mt3, "CHECKPOINT_SHA256", hashlib.sha256(payload).hexdigest())
    cancelled = threading.Event()
    on_exit = cancelled.set if cancellation_point == "stream_exit" else None
    _mock_payload_download(monkeypatch, payload, on_exit=on_exit)
    if cancellation_point == "final_hash":
        original_sha256 = mr_mt3._sha256

        def hash_then_cancel(path):
            digest = original_sha256(path)
            cancelled.set()
            return digest

        monkeypatch.setattr(mr_mt3, "_sha256", hash_then_cancel)

    def replace(*args):
        raise AssertionError("os.replace must not run after cancellation")

    monkeypatch.setattr(mr_mt3.os, "replace", replace)
    with pytest.raises(StageError) as error:
        mr_mt3.ensure_checkpoint(tmp_path, cancel_event=cancelled)
    assert error.value.code == "process_cancelled"
    path = mr_mt3.checkpoint_path(tmp_path)
    assert not path.exists()
    assert list(path.parent.glob("*.tmp")) == []


def test_transport_timeout_is_capped_by_remaining_deadline(tmp_path, monkeypatch):
    payload = b"verified-weights"
    monkeypatch.setattr(mr_mt3, "CHECKPOINT_SHA256", hashlib.sha256(payload).hexdigest())
    calls = _mock_payload_download(monkeypatch, payload)
    monkeypatch.setattr(mr_mt3.time, "monotonic", lambda: 100.0)
    mr_mt3.ensure_checkpoint(tmp_path, timeout=12.5)
    assert calls[0]["timeout"] == 12.5


def test_transport_error_after_cancellation_preserves_cancellation(tmp_path, monkeypatch):
    cancelled = threading.Event()

    def stream(*args, **kwargs):
        cancelled.set()
        raise httpx.ConnectError("offline")

    monkeypatch.setattr(mr_mt3.httpx, "stream", stream)
    with pytest.raises(StageError) as error:
        mr_mt3.ensure_checkpoint(tmp_path, cancel_event=cancelled)
    assert error.value.code == "process_cancelled"


def test_transport_error_after_deadline_preserves_timeout(tmp_path, monkeypatch):
    clock = {"now": 100.0}
    monkeypatch.setattr(mr_mt3.time, "monotonic", lambda: clock["now"])

    def stream(*args, **kwargs):
        clock["now"] = 106.0
        raise httpx.ConnectError("offline")

    monkeypatch.setattr(mr_mt3.httpx, "stream", stream)
    with pytest.raises(StageError) as error:
        mr_mt3.ensure_checkpoint(tmp_path, timeout=5.0)
    assert error.value.code == "process_timeout"


def test_downloaded_digest_mismatch_removes_partial(tmp_path, monkeypatch):
    monkeypatch.setattr(mr_mt3, "CHECKPOINT_SHA256", hashlib.sha256(b"expected").hexdigest())
    _mock_payload_download(monkeypatch, b"different")
    with pytest.raises(StageError) as error:
        mr_mt3.ensure_checkpoint(tmp_path)
    assert (error.value.code, error.value.retryable) == ("model_integrity", False)
    path = mr_mt3.checkpoint_path(tmp_path)
    assert not path.exists()
    assert list(path.parent.glob("*.tmp")) == []
