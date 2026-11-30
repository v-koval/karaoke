"""Tempo map conversion between canonical milliseconds and MIDI ticks.

Canonical score times are integer milliseconds; ticks exist only for MIDI and
notation export. Within one tempo segment ``ticks = ppq * bpm * delta_ms /
60000`` (and its inverse). Arithmetic is exact (:class:`fractions.Fraction`
of the float bpm), and rounding (half up) happens in exactly two places:

* each tempo change's tick position is rounded once, cumulatively, so tempo
  events land on integer ticks and every segment starts on the same tick in
  both directions (:func:`tempo_ticks`);
* a converted position is rounded once, relative to its segment start.

So conversions are deterministic, monotonic, and free of accumulated
floating-point error at segment boundaries.
"""

from __future__ import annotations

import math
from dataclasses import dataclass
from fractions import Fraction
from typing import Any, Mapping, Sequence

MIN_BPM = 20.0
MAX_BPM = 400.0


def _is_int(value: Any) -> bool:
    return ((isinstance(value, int) and not isinstance(value, bool)) or
            (isinstance(value, float) and math.isfinite(value) and value.is_integer()))


@dataclass(frozen=True)
class Tempo:
    time_ms: int
    bpm: float

    def __post_init__(self):
        # JSON Schema integers include integral-valued JSON floats. Normalize
        # only this internal timing value, never the stored score document.
        if _is_int(self.time_ms) and not isinstance(self.time_ms, int):
            object.__setattr__(self, "time_ms", int(self.time_ms))


def _round_half_up(value: Fraction) -> int:
    return math.floor(value + Fraction(1, 2))


def validate_tempos(tempos: Sequence[Tempo]) -> None:
    """A non-empty map starting at 0 ms, strictly increasing, bpm finite in [20, 400]."""
    if not isinstance(tempos, (list, tuple)) or not tempos:
        raise ValueError("tempo map must be a non-empty list")
    previous = None
    for tempo in tempos:
        if not isinstance(tempo, Tempo):
            raise ValueError("tempo map entries must be Tempo values")
        if not _is_int(tempo.time_ms) or tempo.time_ms < 0:
            raise ValueError("tempo time_ms must be a non-negative integer")
        bpm = tempo.bpm
        if isinstance(bpm, bool) or not isinstance(bpm, (int, float)) or not math.isfinite(bpm) or not MIN_BPM <= bpm <= MAX_BPM:
            raise ValueError(f"tempo bpm must be a finite number in [{MIN_BPM:g}, {MAX_BPM:g}]")
        if previous is None and tempo.time_ms != 0:
            raise ValueError("first tempo must start at 0 ms")
        if previous is not None and tempo.time_ms <= previous:
            raise ValueError("tempo times must be strictly increasing")
        previous = tempo.time_ms


def _check_ppq(ppq: Any) -> None:
    if not _is_int(ppq) or ppq <= 0:
        raise ValueError("ppq must be a positive integer")


def _check_position(value: Any, what: str) -> int:
    if not _is_int(value) or value < 0:
        raise ValueError(f"{what} must be a non-negative integer")
    return int(value)


def _rate(tempo: Tempo, ppq: int) -> Fraction:
    """Ticks per millisecond in this segment."""
    return Fraction(ppq) * Fraction(tempo.bpm) / 60000


def tempo_ticks(tempos: Sequence[Tempo], ppq: int) -> list[int]:
    """The integer tick at which each tempo segment starts."""
    validate_tempos(tempos)
    _check_ppq(ppq)
    ticks = [0]
    for tempo, nxt in zip(tempos, tempos[1:]):
        ticks.append(_round_half_up(ticks[-1] + _rate(tempo, ppq) * (nxt.time_ms - tempo.time_ms)))
    return ticks


def ms_to_tick(ms: int, tempos: Sequence[Tempo], ppq: int) -> int:
    ms = _check_position(ms, "ms")
    starts = tempo_ticks(tempos, ppq)
    index = max(i for i, t in enumerate(tempos) if t.time_ms <= ms)
    tempo = tempos[index]
    return _round_half_up(starts[index] + _rate(tempo, ppq) * (ms - tempo.time_ms))


def tick_to_ms(tick: int, tempos: Sequence[Tempo], ppq: int) -> int:
    tick = _check_position(tick, "tick")
    starts = tempo_ticks(tempos, ppq)
    index = max(i for i, start in enumerate(starts) if start <= tick)
    tempo = tempos[index]
    return _round_half_up(tempo.time_ms + (tick - starts[index]) / _rate(tempo, ppq))


def _quarter_starts(tempos: Sequence[Tempo]) -> list[Fraction]:
    """Exact (unrounded) quarter-note position of each tempo change."""
    starts = [Fraction(0)]
    for tempo, nxt in zip(tempos, tempos[1:]):
        starts.append(starts[-1] + Fraction(tempo.bpm) * (nxt.time_ms - tempo.time_ms) / 60000)
    return starts


def ms_to_quarters(ms: int, tempos: Sequence[Tempo]) -> Fraction:
    """Exact quarter-note position of ``ms``: no tick, grid or float rounding."""
    ms = _check_position(ms, "ms")
    validate_tempos(tempos)
    starts = _quarter_starts(tempos)
    index = max(i for i, t in enumerate(tempos) if t.time_ms <= ms)
    tempo = tempos[index]
    return starts[index] + Fraction(tempo.bpm) * (ms - tempo.time_ms) / 60000


def quarters_to_ms(quarters: Fraction | int, tempos: Sequence[Tempo]) -> Fraction:
    """Exact inverse of :func:`ms_to_quarters` (a Fraction of milliseconds)."""
    if isinstance(quarters, bool) or not isinstance(quarters, (int, Fraction)) or quarters < 0:
        raise ValueError("quarters must be a non-negative integer or Fraction")
    validate_tempos(tempos)
    starts = _quarter_starts(tempos)
    index = max(i for i, start in enumerate(starts) if start <= quarters)
    tempo = tempos[index]
    return tempo.time_ms + (Fraction(quarters) - starts[index]) * 60000 / Fraction(tempo.bpm)


def tempos_from_score(score: Mapping[str, Any]) -> list[Tempo]:
    tempos = [Tempo(t["time_ms"], float(t["bpm"])) for t in score["tempos"]]
    validate_tempos(tempos)
    return tempos
