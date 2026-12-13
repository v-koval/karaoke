"""Per-stem Basic Pitch options and note post-filters of the stem_ensemble transcriber.

Starting values; tune them with scripts/evaluate_score_models.py and bump
STEM_PRESETS_VERSION on every change (it is part of the score reuse identity).
"""
from __future__ import annotations

from dataclasses import dataclass, field

from ..adapters.basic_pitch import Options

STEM_PRESETS_VERSION = 1
OCTAVE_SLIP_MAX_MS = 150


@dataclass(frozen=True)
class Preset:
    options: Options = field(default_factory=Options)
    mono: bool = False
    octave_fix: bool = False
    min_velocity: int = 0
    max_polyphony: int | None = None
    quantize: bool = True


PRESETS = {
    "bass": Preset(Options(0.6, 0.4, 80.0, 30.0, 400.0), mono=True, octave_fix=True),
    "guitar": Preset(Options(0.55, 0.35, 100.0, 80.0, 1400.0)),
    "piano": Preset(Options(0.5, 0.3, 80.0, 27.0, 4200.0)),
    "other": Preset(Options(0.6, 0.4, 120.0), min_velocity=25, max_polyphony=6),
    "vocals": Preset(Options(), quantize=False),
}


def _key(note):
    return (note["start_ms"], note["pitch"], note["duration_ms"], note["velocity"])


def monophonic(notes: list[dict]) -> list[dict]:
    out: list[dict] = []
    for note in sorted(notes, key=_key):
        if out and note["start_ms"] < out[-1]["start_ms"] + out[-1]["duration_ms"]:
            active = out[-1]
            if note["velocity"] <= active["velocity"]:
                continue
            active["duration_ms"] = note["start_ms"] - active["start_ms"]
            if active["duration_ms"] <= 0:
                out.pop()
        out.append(dict(note))
    return out


def fix_octaves(notes: list[dict]) -> list[dict]:
    out = [dict(x) for x in sorted(notes, key=_key)]
    for i in range(1, len(out) - 1):
        prev, cur, nxt = out[i - 1], out[i], out[i + 1]
        if (cur["duration_ms"] < OCTAVE_SLIP_MAX_MS and abs(cur["pitch"] - prev["pitch"]) == 12
                and abs(cur["pitch"] - nxt["pitch"]) in (11, 12, 13) and abs(prev["pitch"] - nxt["pitch"]) <= 12
                and (prev["pitch"] < cur["pitch"]) == (nxt["pitch"] < cur["pitch"])):
            moved = cur["pitch"] - 12 if prev["pitch"] < cur["pitch"] else cur["pitch"] + 12
            if 0 <= moved <= 127:
                cur["pitch"] = moved
    return out


def cap_polyphony(notes: list[dict], limit: int) -> list[dict]:
    """Keep at most ``limit`` sounding notes; the quietest is cut short or dropped.

    ``active`` never holds more than ``limit`` notes (it is pruned by end time
    on every step), so the pass is O(n * limit) instead of quadratic.
    """
    kept: list[dict] = []
    active: list[dict] = []
    dropped: set[int] = set()
    for note in sorted(notes, key=_key):
        active = [k for k in active if k["start_ms"] + k["duration_ms"] > note["start_ms"]]
        if len(active) < limit:
            copy = dict(note)
            kept.append(copy)
            active.append(copy)
            continue
        # The new note loses ties: only a louder note cuts off a sounding one.
        weakest = min([*active, note], key=lambda x: (x["velocity"], x is not note, x["pitch"]))
        if weakest is note:
            continue
        weakest["duration_ms"] = note["start_ms"] - weakest["start_ms"]
        active.remove(weakest)
        if weakest["duration_ms"] <= 0:
            dropped.add(id(weakest))
        copy = dict(note)
        kept.append(copy)
        active.append(copy)
    return sorted((k for k in kept if id(k) not in dropped), key=_key)


def apply(stem: str, notes: list[dict]) -> tuple[list[dict], list[dict]]:
    preset = PRESETS[stem]
    out = [dict(x) for x in notes]
    if preset.min_velocity:
        out = [x for x in out if x["velocity"] >= preset.min_velocity]
    if preset.mono:
        out = monophonic(out)
    if preset.octave_fix:
        out = fix_octaves(out)
    if preset.max_polyphony:
        out = cap_polyphony(out, preset.max_polyphony)
    removed = len(notes) - len(out)
    warnings = ([{"code": "notes_filtered", "message": f"{stem} stem: {removed} note(s) removed by the {stem} preset"}]
                if removed else [])
    return out, warnings


def describe() -> dict:
    return {"version": STEM_PRESETS_VERSION,
            "stems": {name: {"options": p.options.describe(), "mono": p.mono, "octave_fix": p.octave_fix,
                             "min_velocity": p.min_velocity, "max_polyphony": p.max_polyphony, "quantize": p.quantize}
                      for name, p in PRESETS.items()}}
