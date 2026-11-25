"""FluidSynth offline MIDI rendering.

The command is exactly ``fluidsynth -ni -F out.wav -r 44100 soundfont.sf2
score.mid`` (no MIDI input driver, no interactive shell, render to a file at
44.1 kHz) and runs through :func:`run_bounded`: an argument list without a
shell, a wall-clock timeout and lease-loss cancellation.

The SoundFont is checked before rendering: a missing file is
``soundfont_missing`` and a file that is not a RIFF ``sfbk`` container with
INFO, sdta and pdta lists is ``soundfont_invalid``; both are deterministic and
not retryable.
"""

from __future__ import annotations

import re
import struct
import threading
from pathlib import Path

from .base import StageError, run_bounded

SAMPLE_RATE = 44100
_VERSION = re.compile(rb"version\s+([0-9][0-9A-Za-z.+-]*)")


def check_soundfont(path: Path) -> None:
    """Validate the RIFF/sfbk top-level structure of a SoundFont 2 file."""
    path = Path(path)
    if not path.is_file():
        raise StageError("soundfont_missing", "The SoundFont file is missing", False)
    size = path.stat().st_size
    bad = StageError("soundfont_invalid", "The SoundFont is not a valid RIFF sfbk file", False)
    if size < 12:
        raise bad
    lists: set[bytes] = set()
    with open(path, "rb") as fh:
        head = fh.read(12)
        riff_size = struct.unpack("<I", head[4:8])[0]
        if head[:4] != b"RIFF" or head[8:12] != b"sfbk" or riff_size + 8 != size:
            raise bad
        offset = 12
        while offset < size:
            fh.seek(offset)
            header = fh.read(12)
            if len(header) < 8:
                raise bad
            length = struct.unpack("<I", header[4:8])[0]
            end = offset + 8 + length + (length & 1)
            if end > size:
                raise bad
            if header[:4] == b"LIST" and len(header) == 12:
                lists.add(header[8:12])
            offset = end
    if not {b"INFO", b"sdta", b"pdta"} <= lists:
        raise bad


def command(midi: Path, soundfont: Path, out: Path, sample_rate: int = SAMPLE_RATE) -> list[str]:
    return ["fluidsynth", "-ni", "-F", str(out), "-r", str(sample_rate), str(soundfont), str(midi)]


def render(midi: Path, soundfont: Path, out: Path, *, timeout: float, cancel_event: threading.Event | None) -> Path:
    """Render ``midi`` with ``soundfont`` to the WAV file ``out``."""
    midi, soundfont, out = Path(midi), Path(soundfont), Path(out)
    check_soundfont(soundfont)
    if not midi.is_file():
        raise StageError("invalid_input", "The MIDI file to render is missing", False)
    out.unlink(missing_ok=True)
    run_bounded(command(midi, soundfont, out), timeout, cancel_event, failure_code="render_failed")
    if not out.is_file() or out.stat().st_size == 0:
        raise StageError("render_failed", "FluidSynth produced no audio", False)
    return out


def version(timeout: float = 30.0) -> str | None:
    """The installed FluidSynth version, or None when it cannot be run."""
    try:
        done = run_bounded(["fluidsynth", "--version"], timeout, None)
    except StageError:
        return None
    match = _VERSION.search(done.stdout + done.stderr)
    return match.group(1).decode("ascii") if match else None
