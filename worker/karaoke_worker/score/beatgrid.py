"""Beat grid from Beat This! beats: tempo map, sixteenth grid and gentle quantization.

A tempo change is recorded only when the local tempo differs from the
current one by more than TEMPO_CHANGE_RATIO for TEMPO_HOLD_BEATS consecutive
beat intervals. Notes snap to the nearest grid line only when they are
within the snap fraction of the local grid step, so swing and triplets stay
where they were played. After quantization same-pitch notes never share an
onset or overlap (the MIDI export needs that).

Notes are at least one grid step long unless the next same-pitch note
clips them (no overlap wins), or the audio end does. Drift under
TEMPO_CHANGE_RATIO is deliberately not written to the tempo map.
"""
from __future__ import annotations

import bisect
import math
import statistics
from typing import Sequence

VERSION = 1
TEMPO_CHANGE_RATIO = 0.02
TEMPO_HOLD_BEATS = 4
TEMPO_SEED_BEATS = 4 * TEMPO_HOLD_BEATS
SEED_TOLERANCE = 0.05
MIN_BEAT_MS = 60000.0 / 400.0
MAX_BEAT_MS = 60000.0 / 20.0
GRID_DIVISIONS = 4
SNAP_FRACTION = 0.30
DRUM_SNAP_FRACTION = 0.25


def describe() -> dict:
    return {"version": VERSION, "tempo_change_ratio": TEMPO_CHANGE_RATIO, "tempo_hold_beats": TEMPO_HOLD_BEATS,
            "tempo_seed_beats": TEMPO_SEED_BEATS, "seed_tolerance": SEED_TOLERANCE,
            "min_beat_ms": MIN_BEAT_MS, "max_beat_ms": MAX_BEAT_MS,
            "grid_divisions": GRID_DIVISIONS, "snap_fraction": SNAP_FRACTION, "drum_snap_fraction": DRUM_SNAP_FRACTION}


def _bpm(value: float) -> float:
    return round(min(400.0, max(20.0, value)), 3)


def _intervals(beats_ms: Sequence[int], who: str) -> list[int]:
    if len(beats_ms) < 2:
        raise ValueError(f"{who} needs at least two beats")
    intervals = [b - a for a, b in zip(beats_ms, beats_ms[1:])]
    if any(i <= 0 for i in intervals):
        raise ValueError("beats must be strictly increasing")
    return intervals


def _seed(window: Sequence[int]) -> float:
    """Opening tempo: median of the window, refined by the mean of the intervals close to it (outliers such as a fill are left out)."""
    median = statistics.median_low(60000.0 / i for i in window)
    close = [i for i in window if abs(60000.0 / i - median) / median <= SEED_TOLERANCE]
    return 60000.0 / (sum(close) / len(close))


def tempo_map(beats_ms: Sequence[int]) -> list[dict]:
    intervals = _intervals(beats_ms, "tempo_map")
    local = [60000.0 / i for i in intervals]
    current = _seed(intervals[:TEMPO_SEED_BEATS])
    tempos = [{"time_ms": 0, "bpm": _bpm(current)}]
    run_start = None
    for i, bpm in enumerate(local):
        if abs(bpm - current) / current <= TEMPO_CHANGE_RATIO:
            run_start = None
            continue
        if run_start is None:
            run_start = i
        if i - run_start + 1 < TEMPO_HOLD_BEATS:
            continue
        candidate = statistics.median(local[run_start:i + 1])
        if abs(candidate - current) / current > TEMPO_CHANGE_RATIO:
            current = candidate
            time_ms = beats_ms[run_start]
            if time_ms > tempos[-1]["time_ms"]:
                tempos.append({"time_ms": time_ms, "bpm": _bpm(current)})
            else:  # run begins at time 0: it replaces the seed tempo
                tempos[-1]["bpm"] = _bpm(current)
        run_start = None
    merged = [tempos[0]]
    for t in tempos[1:]:
        if t["bpm"] != merged[-1]["bpm"]:
            merged.append(t)
    return merged


def grid_lines(beats_ms: Sequence[int], duration_ms: int, divisions: int = GRID_DIVISIONS) -> list[int]:
    """Sorted unique grid times in [0, duration_ms]; beats extended to cover the whole song."""
    intervals = _intervals(beats_ms, "grid_lines")
    if duration_ms <= 0:
        raise ValueError("duration_ms must be positive")
    beats = [float(b) for b in beats_ms]
    first = min(MAX_BEAT_MS, max(MIN_BEAT_MS, float(intervals[0])))
    last = min(MAX_BEAT_MS, max(MIN_BEAT_MS, float(intervals[-1])))
    before = math.ceil(beats[0] / first) if beats[0] > 0 else 0
    after = math.ceil((duration_ms - beats[-1]) / last) if beats[-1] < duration_ms else 0
    beats = ([beats[0] - k * first for k in range(before, 0, -1)] + beats
             + [beats[-1] + k * last for k in range(1, after + 1)])
    lines = set()
    for a, b in zip(beats, beats[1:]):
        for j in range(divisions):
            lines.add(int(a + j * (b - a) / divisions + 0.5))
    lines.add(int(beats[-1] + 0.5))
    return sorted(t for t in lines if 0 <= t <= duration_ms)


def _snap(t: int, lines: Sequence[int], fraction: float) -> tuple[int, int]:
    """(snapped time, local grid step); unchanged when outside the tolerance."""
    if len(lines) < 2:
        return t, 0
    i = bisect.bisect_left(lines, t)
    candidates = [j for j in (i - 1, i) if 0 <= j < len(lines)]
    k = min(candidates, key=lambda j: (abs(lines[j] - t), lines[j]))
    j = min(max(i, 1), len(lines) - 1)  # the gap containing t, the neighbouring gap at the ends
    step = lines[j] - lines[j - 1]
    return (lines[k] if abs(lines[k] - t) <= fraction * step else t), step


def resolve_same_pitch(notes: list[dict]) -> list[dict]:
    """Merge same-pitch notes sharing an onset (keep the longest, then loudest) and clip same-pitch overlaps."""
    ordered = sorted(notes, key=lambda n: (n["start_ms"], n["pitch"], -n["duration_ms"], -n["velocity"]))
    unique, seen = [], set()
    for n in ordered:
        if (n["start_ms"], n["pitch"]) not in seen:
            seen.add((n["start_ms"], n["pitch"]))
            unique.append(dict(n))
    last_by_pitch: dict[int, dict] = {}
    for n in unique:
        prev = last_by_pitch.get(n["pitch"])
        if prev is not None and prev["start_ms"] + prev["duration_ms"] > n["start_ms"]:
            prev["duration_ms"] = n["start_ms"] - prev["start_ms"]
        last_by_pitch[n["pitch"]] = n
    return [n for n in unique if n["duration_ms"] > 0]


def quantize_notes(notes: Sequence[dict], lines: Sequence[int], fraction: float, *, duration_ms: int) -> tuple[list[dict], int]:
    out, moved = [], 0
    for n in notes:
        start0, end0 = n["start_ms"], n["start_ms"] + n["duration_ms"]
        start, step = _snap(start0, lines, fraction)
        end, _ = _snap(end0, lines, fraction)
        if start >= duration_ms > start0:
            start = start0  # never let a snap push a note past the audio end
        snapped = start != start0 or end != end0
        if step:
            end = max(end, start + step)
        end = min(end, duration_ms)
        if start >= duration_ms or end <= start:
            continue
        moved += snapped
        out.append({**n, "start_ms": start, "duration_ms": end - start})
    return resolve_same_pitch(out), moved


def quantize_onsets(notes: Sequence[dict], lines: Sequence[int], fraction: float, *, duration_ms: int) -> list[dict]:
    out = []
    for n in notes:
        start, _ = _snap(n["start_ms"], lines, fraction)
        if start >= duration_ms > n["start_ms"]:
            start = n["start_ms"]
        if start >= duration_ms:
            continue
        out.append({**n, "start_ms": start, "duration_ms": max(1, min(n["duration_ms"], duration_ms - start))})
    return resolve_same_pitch(out)
