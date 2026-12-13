"""CPU Demucs stem separation as a bounded subprocess.

``python -m demucs -n <model> --device cpu -o <out> <working.wav>`` writes
``<out>/<model>/<input stem>/{vocals,drums,bass,other}.wav`` (plus piano and guitar for ``htdemucs_6s``). The model is
downloaded on first use into the Torch/Hugging Face cache, which the worker
locates through the inherited environment (``TORCH_HOME``, ``HF_HOME`` or the
home directory), so a container should mount that cache as a volume.
"""

from __future__ import annotations

import re
import sys
import threading
from pathlib import Path

from .base import StageError, run_bounded

STEMS = ("vocals", "drums", "bass", "other")
SIX_STEMS = STEMS + ("piano", "guitar")
# Only htdemucs_6s writes piano and guitar; keep in step with the stem check in internal/packages/separation.go.
_MODEL_STEMS = {"htdemucs_6s": SIX_STEMS}
DEFAULT_MODEL = "htdemucs"
_MODEL = re.compile(r"^[a-z0-9][a-z0-9_]{0,31}$")


def stems_for(model: str) -> tuple[str, ...]:
    """The stems ``model`` writes (htdemucs_6s adds piano and guitar)."""
    return _MODEL_STEMS.get(model, STEMS)


def validate_model(model: str) -> str:
    if not isinstance(model, str) or not _MODEL.match(model):
        raise StageError("invalid_parameter", "demucs_model must be a short lowercase model name", False)
    return model


def _inside(path: Path, root: Path) -> bool:
    try:
        path.resolve(strict=True).relative_to(root.resolve(strict=True))
    except (OSError, ValueError):
        return False
    return True


def separate(source: Path, out_dir: Path, *, model: str = DEFAULT_MODEL, timeout: float = 3600.0,
             cancel_event: threading.Event | None = None) -> dict[str, Path]:
    """Separate ``source`` into exactly the stems of the model under ``out_dir``."""
    validate_model(model)
    source, out_dir = Path(source), Path(out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)
    command = [sys.executable, "-m", "demucs", "-n", model, "--device", "cpu", "-o", str(out_dir), str(source)]
    try:
        run_bounded(command, timeout, cancel_event)
    except StageError as exc:
        if exc.code == "process_failed":
            raise StageError("separation_failed", f"Demucs ({model}) exited with an error", False) from None
        raise
    stem_dir = out_dir / model / source.stem
    stems: dict[str, Path] = {}
    for name in stems_for(model):
        path = stem_dir / f"{name}.wav"
        if path.is_symlink() or not path.is_file() or not _inside(path, out_dir):
            raise StageError("invalid_output", f"Demucs did not produce the {name} stem inside the workspace", False)
        if path.stat().st_size == 0:
            raise StageError("invalid_output", f"Demucs produced an empty {name} stem", False)
        stems[name] = path.resolve()
    return stems
