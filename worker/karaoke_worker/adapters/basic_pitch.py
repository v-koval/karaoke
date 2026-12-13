"""Spotify Basic Pitch note transcription as a bounded CPU subprocess.

``basic-pitch <out_dir> <stem.wav> --save-midi --save-note-events`` runs
without a shell (through :func:`run_bounded`) with GPUs hidden
(``CUDA_VISIBLE_DEVICES=-1``), writing ``<stem>_basic_pitch.mid`` and
``.csv`` into a fresh, empty per-stem directory. Exactly one MIDI file must
appear directly in that directory (no symlinks, nothing outside it).

Basic Pitch needs TensorFlow, whose wheels exist only for Linux, so it is
installed (``media`` extra, ``sys_platform == 'linux'``) in the Linux worker
image only; elsewhere the CLI is missing and the stage fails with
``tool_unavailable``. The model ships inside the package, so no download
happens at run time.

:func:`read_notes` parses the MIDI with pretty_midi and converts each note
to canonical integer milliseconds (half up). Only production boundaries are
enforced by clamping: a note running past the audio end is shortened to it,
a note shorter than 1 ms after rounding becomes 1 ms, velocity is clamped to
1..127 (``notes_clamped``). Notes that cannot be repaired honestly (start at
or after the end, negative, inverted or nonfinite times, pitch outside
0..127) are dropped with ``notes_rejected``; nothing is silently corrupted.
Basic Pitch's already-paired note events can overlap at the same pitch. Its
``read_notes`` boundary shortens each preceding note to the next same-pitch
onset (``notes_overlap_clipped``), retaining every onset. Simultaneous
same-pitch onsets remain invalid because no MIDI export can pair them safely.
"""

from __future__ import annotations

import math
import os
import shutil
import sys
import threading
from dataclasses import dataclass
from importlib import metadata
from pathlib import Path
from typing import Any, Iterable

from ..lyrics import seconds_to_ms
from .base import StageError, run_bounded

PACKAGE = "basic-pitch"
MIDI_SUFFIXES = (".mid", ".midi")


def version() -> str | None:
    """The installed Basic Pitch version (it pins the bundled model), or None."""
    try:
        return metadata.version(PACKAGE)
    except metadata.PackageNotFoundError:
        return None


def executable() -> str | None:
    """The ``basic-pitch`` console script of this environment, else from PATH."""
    name = "basic-pitch.exe" if os.name == "nt" else "basic-pitch"
    sibling = Path(sys.executable).parent / name
    if sibling.is_file():
        return str(sibling)
    return shutil.which("basic-pitch")


def _inside(path: Path, root: Path) -> bool:
    try:
        path.resolve(strict=True).relative_to(root.resolve(strict=True))
    except (OSError, ValueError):
        return False
    return True


@dataclass(frozen=True)
class Options:
    """Basic Pitch CLI thresholds; None keeps the CLI default."""
    onset_threshold: float | None = None
    frame_threshold: float | None = None
    minimum_note_length_ms: float | None = None
    minimum_frequency: float | None = None
    maximum_frequency: float | None = None

    def args(self) -> list[str]:
        flags = (("--onset-threshold", self.onset_threshold), ("--frame-threshold", self.frame_threshold),
                 ("--minimum-note-length", self.minimum_note_length_ms),
                 ("--minimum-frequency", self.minimum_frequency), ("--maximum-frequency", self.maximum_frequency))
        out: list[str] = []
        for flag, value in flags:
            if value is not None:
                out += [flag, str(float(value))]
        return out

    def describe(self) -> dict:
        return {k: v for k, v in self.__dict__.items() if v is not None}


def transcribe(stem: Path, out_dir: Path, *, timeout: float = 1800.0, cancel_event: threading.Event | None = None,
               options: Options | None = None) -> Path:
    """Run Basic Pitch on one stem; return the single MIDI file it wrote."""
    stem, out_dir = Path(stem).resolve(), Path(out_dir)
    if out_dir.exists() and any(out_dir.iterdir()):
        raise StageError("invalid_input", "Basic Pitch output directory must be empty", False)
    exe = executable()
    if exe is None:
        raise StageError("tool_unavailable", "Basic Pitch is not installed (it runs in the Linux worker image only)", False)
    out_dir.mkdir(parents=True, exist_ok=True)
    out_dir = out_dir.resolve()
    env = dict(os.environ, CUDA_VISIBLE_DEVICES="-1", TF_CPP_MIN_LOG_LEVEL="2")
    command = [exe, str(out_dir), str(stem), "--save-midi", "--save-note-events",
               *(options.args() if options else [])]
    try:
        run_bounded(command, timeout, cancel_event, env=env)
    except StageError as exc:
        if exc.code == "process_failed":
            raise StageError("transcription_failed", "Basic Pitch exited with an error", False) from None
        raise
    midis = [p for p in out_dir.iterdir() if p.suffix.lower() in MIDI_SUFFIXES]
    if len(midis) != 1:
        raise StageError("invalid_output", f"Basic Pitch wrote {len(midis)} MIDI files instead of exactly one", False)
    midi = midis[0]
    if midi.is_symlink() or not midi.is_file() or not _inside(midi, out_dir) or midi.stat().st_size == 0:
        raise StageError("invalid_output", "Basic Pitch did not write a regular MIDI file inside the workspace", False)
    return midi


def _finite(value: Any) -> bool:
    return not isinstance(value, bool) and isinstance(value, (int, float)) and math.isfinite(value)


def notes_from_midi_notes(raw_notes: Iterable[Any], *, duration_ms: int,
                          normalize_overlaps: bool = False) -> tuple[list[dict], list[dict]]:
    """Canonical note drafts (pitch, start_ms, duration_ms, velocity), sorted, and warnings."""
    notes: list[dict] = []
    rejected = clamped = overlap_clipped = 0
    for raw in raw_notes:
        pitch, start, end, velocity = raw.pitch, raw.start, raw.end, raw.velocity
        if (not isinstance(pitch, int) or isinstance(pitch, bool) or not 0 <= pitch <= 127 or not _finite(start)
                or not _finite(end) or start < 0 or end < start or not _finite(velocity)):
            rejected += 1
            continue
        start_ms, end_ms = seconds_to_ms(start), seconds_to_ms(end)
        if start_ms >= duration_ms:
            rejected += 1
            continue
        fixed = False
        if end_ms > duration_ms:
            end_ms, fixed = duration_ms, True
        if end_ms <= start_ms:
            end_ms, fixed = start_ms + 1, True
        vel = int(round(velocity))
        if not 1 <= vel <= 127:
            vel, fixed = min(127, max(1, vel)), True
        clamped += fixed
        notes.append({"pitch": pitch, "start_ms": start_ms, "duration_ms": end_ms - start_ms, "velocity": vel})
    notes.sort(key=lambda n: (n["start_ms"], n["pitch"], n["duration_ms"], n["velocity"]))
    if normalize_overlaps:
        previous_by_pitch = {}
        for note in notes:
            previous = previous_by_pitch.get(note["pitch"])
            if previous is not None and previous["start_ms"] + previous["duration_ms"] > note["start_ms"]:
                if note["start_ms"] <= previous["start_ms"]:
                    raise StageError(
                        "invalid_output",
                        "Basic Pitch produced simultaneous same-pitch note onsets that cannot be exported unambiguously",
                        False,
                    )
                previous["duration_ms"] = note["start_ms"] - previous["start_ms"]
                overlap_clipped += 1
            previous_by_pitch[note["pitch"]] = note
    warnings = []
    if clamped:
        warnings.append({"code": "notes_clamped", "message": f"{clamped} transcribed note(s) were clamped to the audio length or MIDI ranges"})
    if rejected:
        warnings.append({"code": "notes_rejected", "message": f"{rejected} transcribed note(s) had invalid timing or pitch and were dropped"})
    if overlap_clipped:
        warnings.append({"code": "notes_overlap_clipped",
                         "message": f"{overlap_clipped} Basic Pitch note(s) were shortened at the next same-pitch onset"})
    return notes, warnings


def read_notes(midi: Path, *, duration_ms: int) -> tuple[list[dict], list[dict]]:
    """Notes of every instrument in ``midi`` (see :func:`notes_from_midi_notes`)."""
    try:
        import pretty_midi
    except ImportError:
        raise StageError("tool_unavailable", "pretty_midi is not installed (install the media extra)", False) from None
    try:
        pm = pretty_midi.PrettyMIDI(str(midi))
    except Exception:
        raise StageError("invalid_output", "Basic Pitch wrote a MIDI file that cannot be read", False) from None
    return notes_from_midi_notes(
        (n for inst in pm.instruments for n in inst.notes),
        duration_ms=duration_ms,
        normalize_overlaps=True,
    )


def transcribe_notes(stem: Path, out_dir: Path, *, duration_ms: int, timeout: float = 1800.0,
                     cancel_event: threading.Event | None = None) -> tuple[list[dict], list[dict]]:
    """Transcribe one stem and return its canonical note drafts and warnings."""
    return read_notes(transcribe(stem, out_dir, timeout=timeout, cancel_event=cancel_event), duration_ms=duration_ms)
