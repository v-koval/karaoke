import hashlib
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
        yield self.body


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
