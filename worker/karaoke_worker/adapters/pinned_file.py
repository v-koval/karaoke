"""One pinned model file: official URL, SHA-256-verified, cached, never re-downloaded once verified."""
from __future__ import annotations

import hashlib
import os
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


def _check(cancel_event: threading.Event | None, deadline: float, what: str) -> float:
    if cancel_event is not None and cancel_event.is_set():
        raise StageError("process_cancelled", f"{what} download was cancelled", True)
    remaining = deadline - time.monotonic()
    if remaining <= 0:
        raise StageError("model_download_failed", f"{what} download timed out", True)
    return remaining


def ensure(url: str, sha256: str, path: Path, *, what: str, timeout: float = 300.0,
           cancel_event: threading.Event | None = None) -> Path:
    """Return ``path`` holding exactly the file with ``sha256``, downloading it from ``url`` once."""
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
    _check(cancel_event, deadline, what)
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
    except OSError:
        raise StageError("model_unavailable", f"The {what} cache is not writable", False) from None
    partial = path.with_name(f".{path.name}.{os.getpid()}.tmp")
    try:
        partial.unlink(missing_ok=True)
        with httpx.stream("GET", url, follow_redirects=True, timeout=min(30.0, _check(cancel_event, deadline, what))) as response:
            response.raise_for_status()
            with partial.open("xb") as handle:
                for chunk in response.iter_bytes(1 << 20):
                    _check(cancel_event, deadline, what)
                    handle.write(chunk)
        if _sha256(partial) != sha256:
            raise StageError("model_integrity", f"The downloaded {what} failed SHA-256 verification", False)
        os.replace(partial, path)
        return path
    except httpx.HTTPStatusError as error:
        status = error.response.status_code
        if 400 <= status < 500 and status not in (408, 429):
            raise StageError("model_unavailable", f"The pinned {what} is not available", False) from None
        raise StageError("model_download_failed", f"The pinned {what} could not be downloaded", True) from None
    except httpx.HTTPError:
        raise StageError("model_download_failed", f"The pinned {what} could not be downloaded", True) from None
    except OSError:
        raise StageError("model_unavailable", f"The {what} could not be written to its cache", False) from None
    finally:
        try:
            partial.unlink(missing_ok=True)
        except OSError:
            pass
