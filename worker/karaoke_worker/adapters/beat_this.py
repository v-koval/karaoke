"""Beat This! (CPJKU, MIT code and weights): beats and downbeats on CPU in a bounded subprocess."""
from __future__ import annotations

import json
import math
import os
import re
import sys
import threading
from dataclasses import dataclass
from importlib import metadata
from pathlib import Path

from ..lyrics import seconds_to_ms
from . import pinned_file
from .base import StageError, run_bounded

PACKAGE = "beat-this"
CHECKPOINT_NAME = "final0"
CHECKPOINT_URL = "https://cloud.cp.jku.at/public.php/dav/files/7ik4RrBKTS273gp/final0.ckpt"
CHECKPOINT_SHA256 = "8c328b45f59d8dd3dff219253ff6a8d6482be57d0133a29140e2febbf8eb8331"
assert re.fullmatch(r"[0-9a-f]{64}", CHECKPOINT_SHA256), "pin the Beat This! checkpoint SHA-256"


@dataclass(frozen=True)
class Beats:
    beats_ms: list[int]
    downbeats_ms: list[int]


def version() -> str | None:
    try:
        return metadata.version(PACKAGE)
    except metadata.PackageNotFoundError:
        return None


def provenance() -> dict:
    return {"beat_this": version(), "checkpoint": CHECKPOINT_NAME, "checkpoint_sha256": CHECKPOINT_SHA256,
            "device": "cpu", "dbn": False}


def ensure_checkpoint(cache_dir: Path, *, timeout: float = 300.0, cancel_event: threading.Event | None = None) -> Path:
    return pinned_file.ensure(CHECKPOINT_URL, CHECKPOINT_SHA256, Path(cache_dir) / CHECKPOINT_SHA256 / f"{CHECKPOINT_NAME}.ckpt",
                              what="Beat This! checkpoint", timeout=timeout, cancel_event=cancel_event)


def _times(raw, duration_ms: int, what: str) -> list[int]:
    if not isinstance(raw, list):
        raise StageError("invalid_output", f"Beat This! {what} are not a list", False)
    out = set()
    for value in raw:
        if isinstance(value, bool) or not isinstance(value, (int, float)) or not math.isfinite(value) or value < 0:
            raise StageError("invalid_output", f"Beat This! produced an invalid {what[:-1]} time", False)
        ms = seconds_to_ms(value)
        if ms < duration_ms:
            out.add(ms)
    return sorted(out)


def track(working: Path, out_dir: Path, cache_dir: Path, *, duration_ms: int, timeout: float = 1800.0,
          download_timeout: float = 300.0, cancel_event: threading.Event | None = None) -> Beats:
    """Beat and downbeat times (integer ms inside the audio) of ``working``."""
    if version() is None:
        raise StageError("model_unavailable", "The pinned beat-this package is not installed", False)
    checkpoint = ensure_checkpoint(cache_dir, timeout=download_timeout, cancel_event=cancel_event)
    out_dir = Path(out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)
    output = out_dir / "beats.json"
    try:
        output.unlink(missing_ok=True)  # a stale result from an earlier attempt must never pass as fresh
    except OSError:
        raise StageError("invalid_input", "The Beat This! output directory is not writable", False) from None
    # -P keeps the working directory off sys.path. Not -I: the package and its
    # dependencies live in the worker venv and -I would also drop the PYTHON*
    # environment the image sets. The checkpoint itself is SHA-256 pinned.
    command = [sys.executable, "-P", "-m", "karaoke_worker.adapters.beat_this_inference", str(Path(checkpoint).resolve()),
               str(Path(working).resolve()), str(output)]
    run_bounded(command, timeout, cancel_event, env=dict(os.environ, CUDA_VISIBLE_DEVICES="-1"),
                failure_code="beat_tracking_failed")
    try:
        regular = output.is_file() and not output.is_symlink()
    except OSError:
        regular = False
    if not regular:
        raise StageError("invalid_output", "Beat This! did not write a regular beats file", False)
    try:
        raw = json.loads(output.read_text(encoding="utf-8"))
    except (OSError, UnicodeDecodeError, ValueError):
        raise StageError("invalid_output", "Beat This! did not write valid beats JSON", False) from None
    if not isinstance(raw, dict) or set(raw) != {"beats", "downbeats"}:
        raise StageError("invalid_output", "Beat This! beats JSON has unexpected fields", False)
    return Beats(_times(raw["beats"], duration_ms, "beats"), _times(raw["downbeats"], duration_ms, "downbeats"))
