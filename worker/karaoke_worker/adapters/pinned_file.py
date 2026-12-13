"""One pinned model file: official URL, SHA-256-verified, cached, never re-downloaded once verified."""
from __future__ import annotations

import hashlib
import os
import tempfile
import threading
import time
from pathlib import Path

import httpx

from .base import StageError


def _sha256(path: Path) -> str:
    digest = hashlib.sha256()
    with open(path, "rb") as fh:
        for chunk in iter(lambda: fh.read(1 << 20), b""):
            digest.update(chunk)
    return digest.hexdigest()


def _check(cancel_event: threading.Event | None, deadline: float, what: str,
           timeout_code: str = "model_download_failed") -> float:
    if cancel_event is not None and cancel_event.is_set():
        raise StageError("process_cancelled", f"{what} download was cancelled", True)
    remaining = deadline - time.monotonic()
    if remaining <= 0:
        raise StageError(timeout_code, f"{what} download exceeded its time limit", True)
    return remaining


def ensure(url: str, sha256: str, path: Path, *, what: str, timeout: float = 300.0,
           cancel_event: threading.Event | None = None, timeout_code: str = "model_download_failed") -> Path:
    """Return ``path`` holding exactly the file with ``sha256``, downloading it from ``url`` once.

    ``timeout`` bounds the whole download (cancel and deadline are checked on every received chunk).
    """
    path = Path(path)
    try:
        present = path.exists() or path.is_symlink()
    except OSError:
        raise StageError("model_unavailable", f"The {what} cache could not be accessed", False) from None
    if present:
        try:
            if path.is_file() and not path.is_symlink() and _sha256(path) == sha256:
                return path
            path.unlink()
        except OSError:
            raise StageError("model_unavailable", f"The {what} cache could not be read or cleaned", False) from None
        raise StageError("model_integrity", f"The cached {what} failed SHA-256 verification", False)
    deadline = time.monotonic() + timeout

    def check() -> float:
        return _check(cancel_event, deadline, what, timeout_code)

    check()
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
        fd, name = tempfile.mkstemp(dir=path.parent, prefix=f".{path.name}.", suffix=".tmp")
    except OSError:
        raise StageError("model_unavailable", f"The {what} cache is not writable", False) from None
    partial = Path(name)
    try:
        with os.fdopen(fd, "wb") as handle:
            # mkstemp creates 0600; the verified model is not secret and other
            # local users (e.g. the evaluation runner) may read the shared cache.
            os.chmod(partial, 0o644)
            with httpx.stream("GET", url, follow_redirects=True, timeout=min(30.0, check())) as response:
                response.raise_for_status()
                for chunk in response.iter_bytes(None):
                    check()
                    handle.write(chunk)
        check()
        digest = _sha256(partial)
        check()
        if digest != sha256:
            raise StageError("model_integrity", f"The downloaded {what} failed SHA-256 verification", False)
        check()
        os.replace(partial, path)
        return path
    except httpx.HTTPStatusError as error:
        check()
        status = error.response.status_code
        if 400 <= status < 500 and status not in (408, 429):
            raise StageError("model_unavailable", f"The pinned {what} is not available", False) from None
        raise StageError("model_download_failed", f"The pinned {what} could not be downloaded", True) from None
    except httpx.HTTPError:
        check()
        raise StageError("model_download_failed", f"The pinned {what} could not be downloaded", True) from None
    except OSError:
        raise StageError("model_unavailable", f"The {what} could not be written to its cache", False) from None
    finally:
        try:
            partial.unlink(missing_ok=True)
        except OSError:
            pass
