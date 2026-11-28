"""Pinned MR-MT3 checkpoint cache and bounded CPU inference."""
from __future__ import annotations

import hashlib
import json
import os
import sys
import threading
import time
from dataclasses import dataclass
from importlib import metadata as package_metadata
from pathlib import Path
from typing import Any

import httpx

from .base import StageError, run_bounded

MODEL_ID = "mr_mt3"
MT3_INFER_COMMIT = "2ea7d3ebbce9ea7bb65110a779e59ac357f2d7e4"
MR_MT3_COMMIT = "826ea84a933f93cd707d11e91af711f1d19c8d79"
CHECKPOINT_REVISION = "7bd24c3e1dc26468a6a9354c0a4f174405c9bad8"
CHECKPOINT_SHA256 = "b8a3807ed265059abd25ad7f68142c06c35e8f6144dcaa45bd55946a3745398f"
CHECKPOINT_URL = ("https://huggingface.co/gudgud1014/MR-MT3/resolve/"
                  f"{CHECKPOINT_REVISION}/mt3.pth")
MODEL_DRAFT_VERSION = 1


def version():
    try:
        return package_metadata.version("mt3-infer")
    except package_metadata.PackageNotFoundError:
        return None


def provenance():
    return {"model_id": MODEL_ID, "mt3_infer_commit": MT3_INFER_COMMIT,
            "mr_mt3_commit": MR_MT3_COMMIT, "checkpoint_revision": CHECKPOINT_REVISION,
            "checkpoint_sha256": CHECKPOINT_SHA256, "mt3_infer": version(), "device": "cpu",
            "num_beams": 1, "max_length": 1024, "model_draft": MODEL_DRAFT_VERSION}


@dataclass(frozen=True)
class TranscriptionResult:
    midi: Path
    metadata: dict[str, Any]


def transcribe(working, out_dir, cache_dir, *, timeout=7200.0, download_timeout=300.0, cancel_event=None):
    working = Path(working).resolve()
    if version() is None:
        raise StageError("model_unavailable", "The pinned mt3-infer package is not installed", False)
    out_dir = Path(out_dir).resolve()
    try:
        if out_dir.exists() and (not out_dir.is_dir() or any(out_dir.iterdir())):
            raise StageError("invalid_input", "MR-MT3 output directory must be empty", False)
        out_dir.mkdir(parents=True, exist_ok=True)
    except OSError:
        raise StageError("invalid_input", "MR-MT3 output directory could not be prepared", False) from None
    checkpoint = ensure_checkpoint(cache_dir, timeout=download_timeout, cancel_event=cancel_event)
    output, metadata_path = out_dir / "mr_mt3.mid", out_dir / "inference.json"
    command = [sys.executable, "-m", "karaoke_worker.adapters.mr_mt3_inference", str(working),
               str(output), str(checkpoint.resolve()), str(metadata_path)]
    env = dict(os.environ, CUDA_VISIBLE_DEVICES="-1", TF_CPP_MIN_LOG_LEVEL="2")
    started = time.monotonic()
    run_bounded(command, timeout, cancel_event, env=env, failure_code="transcription_failed")
    try:
        valid_midi = output.is_file() and not output.is_symlink() and output.stat().st_size > 0
    except OSError:
        valid_midi = False
    if not valid_midi:
        raise StageError("invalid_output", "MR-MT3 did not produce a regular MIDI file", False)
    try:
        raw = json.loads(metadata_path.read_text(encoding="utf-8"))
    except (OSError, UnicodeDecodeError, ValueError):
        raise StageError("invalid_output", "MR-MT3 did not produce valid inference metadata", False) from None
    if (not isinstance(raw, dict)
            or set(raw) != {"invalid_events", "dropped_events", "peak_rss_bytes"}
            or any(not isinstance(raw[k], int) or isinstance(raw[k], bool) or raw[k] < 0
                   for k in ("invalid_events", "dropped_events"))
            or (raw["peak_rss_bytes"] is not None and
                (not isinstance(raw["peak_rss_bytes"], int)
                 or isinstance(raw["peak_rss_bytes"], bool) or raw["peak_rss_bytes"] < 0))):
        raise StageError("invalid_output", "MR-MT3 inference metadata has invalid counters", False)
    metadata = {**provenance(), **raw, "elapsed_ms": round((time.monotonic() - started) * 1000)}
    return TranscriptionResult(output, metadata)


def checkpoint_path(cache_dir):
    return Path(cache_dir) / CHECKPOINT_SHA256 / "mt3.pth"


def _sha256(path):
    digest = hashlib.sha256()
    with Path(path).open("rb") as handle:
        for chunk in iter(lambda: handle.read(1 << 20), b""):
            digest.update(chunk)
    return digest.hexdigest()


def _check_download(cancel_event, deadline):
    if cancel_event is not None and cancel_event.is_set():
        raise StageError("process_cancelled", "MR-MT3 checkpoint download was cancelled", True)
    remaining = deadline - time.monotonic()
    if remaining <= 0:
        raise StageError("process_timeout", "MR-MT3 checkpoint download exceeded its time limit", True)
    return remaining


def _discard_partial(partial):
    try:
        partial.unlink(missing_ok=True)
    except OSError:
        pass


def ensure_checkpoint(cache_dir, *, timeout=300.0, cancel_event=None):
    path = checkpoint_path(cache_dir)
    try:
        present = path.exists() or path.is_symlink()
    except OSError:
        raise StageError("model_unavailable", "The MR-MT3 model cache could not be accessed", False) from None
    if present:
        try:
            regular = path.is_file() and not path.is_symlink()
        except OSError:
            raise StageError("model_unavailable", "The MR-MT3 model cache could not be accessed", False) from None
        if regular:
            try:
                if _sha256(path) == CHECKPOINT_SHA256:
                    return path
            except OSError:
                raise StageError("model_unavailable", "The MR-MT3 model cache could not be read", False) from None
        try:
            path.unlink()
        except OSError:
            raise StageError("model_unavailable", "The corrupt MR-MT3 checkpoint could not be removed", False) from None
        raise StageError("model_integrity", "The cached MR-MT3 checkpoint failed SHA-256 verification", False)

    deadline = time.monotonic() + timeout
    _check_download(cancel_event, deadline)
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
    except OSError:
        raise StageError("model_unavailable", "The MR-MT3 model cache is not writable", False) from None
    partial = path.with_name(f".{path.name}.{os.getpid()}.tmp")
    try:
        partial.unlink(missing_ok=True)
    except OSError:
        raise StageError("model_unavailable", "The stale MR-MT3 partial checkpoint could not be removed", False) from None

    try:
        remaining = _check_download(cancel_event, deadline)
        with httpx.stream("GET", CHECKPOINT_URL, follow_redirects=True,
                          timeout=min(30.0, remaining)) as response:
            response.raise_for_status()
            with partial.open("xb") as handle:
                for chunk in response.iter_bytes(1 << 20):
                    _check_download(cancel_event, deadline)
                    handle.write(chunk)
        _check_download(cancel_event, deadline)
        digest = _sha256(partial)
        _check_download(cancel_event, deadline)
        if digest != CHECKPOINT_SHA256:
            raise StageError("model_integrity", "The downloaded MR-MT3 checkpoint failed SHA-256 verification", False)
        _check_download(cancel_event, deadline)
        os.replace(partial, path)
        return path
    except httpx.HTTPStatusError as error:
        _check_download(cancel_event, deadline)
        status = error.response.status_code
        if 400 <= status < 500 and status not in (408, 429):
            raise StageError("model_unavailable", "The pinned MR-MT3 checkpoint is not available", False) from None
        raise StageError("model_download_failed", "The pinned MR-MT3 checkpoint could not be downloaded", True) from None
    except httpx.HTTPError:
        _check_download(cancel_event, deadline)
        raise StageError("model_download_failed", "The pinned MR-MT3 checkpoint could not be downloaded", True) from None
    except OSError:
        raise StageError("model_unavailable", "The MR-MT3 model cache could not be written", False) from None
    finally:
        _discard_partial(partial)
