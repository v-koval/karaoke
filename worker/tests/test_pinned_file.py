import hashlib
import os
import threading

import httpx
import pytest

from karaoke_worker.adapters import pinned_file
from karaoke_worker.adapters.base import StageError

BODY = b"checkpoint bytes"
SHA = hashlib.sha256(BODY).hexdigest()
URL = "https://example.invalid/model.ckpt"


class FakeStream:
    def __init__(self, body, status=200):
        self.body, self.status = body, status

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        return False

    def raise_for_status(self):
        if self.status >= 400:
            raise httpx.HTTPStatusError("bad", request=httpx.Request("GET", URL), response=httpx.Response(self.status))

    def iter_bytes(self, size):
        # A chunk size makes httpx buffer until it is full, which hides the deadline.
        assert size is None, "iterate every network read so the deadline is checked"
        for chunk in self.body if isinstance(self.body, list) else [self.body]:
            self.on_chunk()
            yield chunk

    def on_chunk(self):
        pass


def test_downloads_verifies_and_caches(tmp_path, monkeypatch):
    calls = []
    monkeypatch.setattr(pinned_file.httpx, "stream", lambda *a, **k: calls.append(a) or FakeStream(BODY))
    path = pinned_file.ensure(URL, SHA, tmp_path / SHA / "model.ckpt", what="Test model")
    assert path.read_bytes() == BODY and len(calls) == 1
    monkeypatch.setattr(pinned_file.httpx, "stream", lambda *a, **k: pytest.fail("verified file must be reused"))
    assert pinned_file.ensure(URL, SHA, tmp_path / SHA / "model.ckpt", what="Test model") == path


def test_wrong_download_is_discarded(tmp_path, monkeypatch):
    monkeypatch.setattr(pinned_file.httpx, "stream", lambda *a, **k: FakeStream(b"other"))
    with pytest.raises(StageError) as err:
        pinned_file.ensure(URL, SHA, tmp_path / "model.ckpt", what="Test model")
    assert err.value.code == "model_integrity"
    assert list(tmp_path.iterdir()) == []


def test_corrupt_cache_is_removed_and_reported(tmp_path, monkeypatch):
    path = tmp_path / "model.ckpt"
    path.write_bytes(b"corrupt")
    with pytest.raises(StageError) as err:
        pinned_file.ensure(URL, SHA, path, what="Test model")
    assert err.value.code == "model_integrity" and not path.exists()


def test_missing_remote_is_model_unavailable(tmp_path, monkeypatch):
    monkeypatch.setattr(pinned_file.httpx, "stream", lambda *a, **k: FakeStream(b"", status=404))
    with pytest.raises(StageError) as err:
        pinned_file.ensure(URL, SHA, tmp_path / "model.ckpt", what="Test model")
    assert (err.value.code, err.value.retryable) == ("model_unavailable", False)


def test_server_error_is_retryable_download_failure(tmp_path, monkeypatch):
    monkeypatch.setattr(pinned_file.httpx, "stream", lambda *a, **k: FakeStream(b"", status=503))
    with pytest.raises(StageError) as err:
        pinned_file.ensure(URL, SHA, tmp_path / "model.ckpt", what="Test model")
    assert (err.value.code, err.value.retryable) == ("model_download_failed", True)


def test_cancelled_before_download_leaves_nothing(tmp_path, monkeypatch):
    monkeypatch.setattr(pinned_file.httpx, "stream", lambda *a, **k: pytest.fail("must not download"))
    cancel = threading.Event()
    cancel.set()
    with pytest.raises(StageError) as err:
        pinned_file.ensure(URL, SHA, tmp_path / "model.ckpt", what="Test model", cancel_event=cancel)
    assert err.value.code == "process_cancelled"
    assert list(tmp_path.iterdir()) == []


def test_trickling_download_hits_the_total_deadline(tmp_path, monkeypatch):
    clock = {"now": 0.0}
    monkeypatch.setattr(pinned_file.time, "monotonic", lambda: clock["now"])
    stream = FakeStream([b"a"] * 100)
    stream.on_chunk = lambda: clock.__setitem__("now", clock["now"] + 10.0)
    monkeypatch.setattr(pinned_file.httpx, "stream", lambda *a, **k: stream)
    with pytest.raises(StageError) as err:
        pinned_file.ensure(URL, SHA, tmp_path / "model.ckpt", what="Test model", timeout=300.0)
    assert (err.value.code, err.value.retryable) == ("model_download_failed", True)
    assert list(tmp_path.iterdir()) == []


def test_timeout_code_is_configurable(tmp_path, monkeypatch):
    clock = {"now": 0.0}
    monkeypatch.setattr(pinned_file.time, "monotonic", lambda: clock["now"])
    stream = FakeStream([b"a"] * 5)
    stream.on_chunk = lambda: clock.__setitem__("now", clock["now"] + 100.0)
    monkeypatch.setattr(pinned_file.httpx, "stream", lambda *a, **k: stream)
    with pytest.raises(StageError) as err:
        pinned_file.ensure(URL, SHA, tmp_path / "model.ckpt", what="Test model", timeout=50.0, timeout_code="process_timeout")
    assert err.value.code == "process_timeout"


def test_midstream_cancel_removes_partial(tmp_path, monkeypatch):
    cancel = threading.Event()
    stream = FakeStream([b"a"] * 5)
    stream.on_chunk = cancel.set
    monkeypatch.setattr(pinned_file.httpx, "stream", lambda *a, **k: stream)
    with pytest.raises(StageError) as err:
        pinned_file.ensure(URL, SHA, tmp_path / "model.ckpt", what="Test model", cancel_event=cancel)
    assert err.value.code == "process_cancelled"
    assert list(tmp_path.iterdir()) == []


def test_transport_error_after_cancel_reports_cancel(tmp_path, monkeypatch):
    cancel = threading.Event()

    def stream(*a, **k):
        cancel.set()
        raise httpx.ReadTimeout("slow")

    monkeypatch.setattr(pinned_file.httpx, "stream", stream)
    with pytest.raises(StageError) as err:
        pinned_file.ensure(URL, SHA, tmp_path / "model.ckpt", what="Test model", cancel_event=cancel)
    assert err.value.code == "process_cancelled"


def test_connect_error_is_retryable(tmp_path, monkeypatch):
    def stream(*a, **k):
        raise httpx.ConnectError("offline")

    monkeypatch.setattr(pinned_file.httpx, "stream", stream)
    with pytest.raises(StageError) as err:
        pinned_file.ensure(URL, SHA, tmp_path / "model.ckpt", what="Test model")
    assert (err.value.code, err.value.retryable) == ("model_download_failed", True)
    assert list(tmp_path.iterdir()) == []


@pytest.mark.parametrize("status", [408, 429])
def test_transient_client_errors_are_retryable(tmp_path, monkeypatch, status):
    monkeypatch.setattr(pinned_file.httpx, "stream", lambda *a, **k: FakeStream(b"", status=status))
    with pytest.raises(StageError) as err:
        pinned_file.ensure(URL, SHA, tmp_path / "model.ckpt", what="Test model")
    assert (err.value.code, err.value.retryable) == ("model_download_failed", True)


def test_symlinked_cache_entry_is_removed_and_reported(tmp_path):
    real = tmp_path / "real.ckpt"
    real.write_bytes(BODY)
    link = tmp_path / "model.ckpt"
    try:
        link.symlink_to(real)
    except OSError:
        pytest.skip("symlinks not permitted")
    with pytest.raises(StageError) as err:
        pinned_file.ensure(URL, SHA, link, what="Test model")
    assert err.value.code == "model_integrity" and not link.is_symlink() and real.exists()


@pytest.mark.skipif(os.name != "posix", reason="POSIX file modes")
def test_verified_file_is_world_readable(tmp_path, monkeypatch):
    monkeypatch.setattr(pinned_file.httpx, "stream", lambda *a, **k: FakeStream(BODY))
    path = pinned_file.ensure(URL, SHA, tmp_path / "model.ckpt", what="Test model")
    assert path.stat().st_mode & 0o777 == 0o644
