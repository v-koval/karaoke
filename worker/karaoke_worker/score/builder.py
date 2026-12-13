"""Assemble the editable score draft (contract v1) and its exports.

Track layout (fixed order and channels, so drafts of every song look alike):

=========================  =======  =======  =======================  =====
track                      kind     channel  program                  muted
=========================  =======  =======  =======================  =====
Bass (bass stem)           pitched  0        33 (GM Electric Bass)    no
Other (other stem)         pitched  1        configurable, default 0  no
Drums (drums onsets)       drums    9        0                        no
Vocal melody (reference)   pitched  2        53 (GM Voice Oohs)       yes
=========================  =======  =======  =======================  =====

The ``ensemble`` layout (stem_ensemble transcriber) has six tracks:

=========================  =======  =======  =======================  =====
track                      kind     channel  program                  muted
=========================  =======  =======  =======================  =====
Bass                       pitched  0        33 (GM Electric Bass)    no
Guitar                     pitched  1        27 (GM Electric Guitar)  no
Piano                      pitched  3        0 (GM Grand Piano)       no
Other                      pitched  4        48 (GM String Ensemble)  no
Drums                      drums    9        0                        no
Vocal melody (reference)   pitched  2        53 (GM Voice Oohs)       yes
=========================  =======  =======  =======================  =====

The vocal melody is a muted reference for editing: it stays in the canonical
JSON but never sounds in MIDI/MusicXML exports or renders. The score has one
tempo at 0 ms (or the given tempo map), ``duration_ms`` from ingest and PPQ 480. Notes are sorted by
``(start_ms, pitch, duration_ms, velocity)`` and get UUIDv5 ids of the seed
(the job input hash), the track role and their index, so a recomputation of
the same input yields identical ids. An empty stem keeps a valid empty track
and adds ``notes_empty``; a draft without any notes is allowed (publication
rules for intentional silence belong to the render stage).
"""

from __future__ import annotations

import uuid
from pathlib import Path
from typing import Any, Mapping

from ..contracts import contract_json_dumps
from ..domain import validate_score
from .midi import score_to_midi_bytes
from .musicxml import score_to_musicxml_bytes

SCHEMA_VERSION = 1
PPQ = 480
SCORE_NAMESPACE = uuid.UUID("9a4c2e71-5b3d-5f08-8e6a-1d7c4b2f9e35")
DEFAULT_VOLUME, DEFAULT_PAN = 100, 64
ROLES = ("bass", "other", "drums", "vocals")
EXPORT_NAMES = {"score": "score.json", "midi": "score.mid", "musicxml": "score.musicxml"}


ENSEMBLE_ROLES = ("bass", "guitar", "piano", "other", "drums", "vocals")


def _layout(other_program: int, layout: str = "classic") -> dict[str, dict[str, Any]]:
    if layout == "ensemble":
        return {
            "bass": {"name": "Bass", "kind": "pitched", "channel": 0, "program": 33, "muted": False},
            "guitar": {"name": "Guitar", "kind": "pitched", "channel": 1, "program": 27, "muted": False},
            "piano": {"name": "Piano", "kind": "pitched", "channel": 3, "program": 0, "muted": False},
            "other": {"name": "Other", "kind": "pitched", "channel": 4, "program": 48, "muted": False},
            "drums": {"name": "Drums", "kind": "drums", "channel": 9, "program": 0, "muted": False},
            "vocals": {"name": "Vocal melody (reference)", "kind": "pitched", "channel": 2, "program": 53, "muted": True},
        }
    if layout != "classic":
        raise ValueError(f"unknown score layout {layout!r}")
    return {
        "bass": {"name": "Bass", "kind": "pitched", "channel": 0, "program": 33, "muted": False},
        "other": {"name": "Other", "kind": "pitched", "channel": 1, "program": other_program, "muted": False},
        "drums": {"name": "Drums", "kind": "drums", "channel": 9, "program": 0, "muted": False},
        "vocals": {"name": "Vocal melody (reference)", "kind": "pitched", "channel": 2, "program": 53, "muted": True},
    }


def track_id(seed: str, role: str) -> str:
    return str(uuid.uuid5(SCORE_NAMESPACE, f"{seed}:track:{role}"))


def note_id(seed: str, role: str, index: int) -> str:
    return str(uuid.uuid5(SCORE_NAMESPACE, f"{seed}:note:{role}:{index}"))


def build_score(*, seed: str, duration_ms: int, tempo_bpm: float, stem_notes: Mapping[str, list[dict]],
                other_program: int = 0, layout: str = "classic",
                tempos: list[dict] | None = None) -> tuple[dict, list[dict]]:
    """Return ``(score, warnings)``; the score passes domain validation."""
    specs = _layout(other_program, layout)
    roles = ENSEMBLE_ROLES if layout == "ensemble" else ROLES
    tracks, warnings = [], []
    for role in roles:
        spec = specs[role]
        raw = sorted(stem_notes.get(role, []), key=lambda n: (n["start_ms"], n["pitch"], n["duration_ms"], n["velocity"]))
        notes = [{"id": note_id(seed, role, i), "pitch": n["pitch"], "start_ms": n["start_ms"], "duration_ms": n["duration_ms"],
                  "velocity": n["velocity"]} for i, n in enumerate(raw)]
        if not notes:
            warnings.append({"code": "notes_empty", "message": f"No notes were detected for the {spec['name']} track"})
        tracks.append({"id": track_id(seed, role), "name": spec["name"], "kind": spec["kind"], "channel": spec["channel"],
                       "program": spec["program"], "volume": DEFAULT_VOLUME, "pan": DEFAULT_PAN, "muted": spec["muted"],
                       "notes": notes})
    score = {"schema_version": SCHEMA_VERSION, "duration_ms": duration_ms, "ppq": PPQ,
             "tempos": [dict(t) for t in tempos] if tempos else [{"time_ms": 0, "bpm": tempo_bpm}],
             "tracks": tracks}
    validate_score(score)
    return score, warnings


def write_exports(score: Mapping[str, Any], directory: Path) -> dict[str, Path]:
    """Write score.json (UTF-8, no NaN), score.mid and score.musicxml; deterministic bytes."""
    validate_score(dict(score))
    payloads = {
        "score": contract_json_dumps(score).encode("utf-8"),
        "midi": score_to_midi_bytes(score),
        "musicxml": score_to_musicxml_bytes(score),
    }
    directory = Path(directory)
    directory.mkdir(parents=True, exist_ok=True)
    paths = {}
    for kind, data in payloads.items():
        path = directory / EXPORT_NAMES[kind]
        path.write_bytes(data)
        paths[kind] = path
    return paths
