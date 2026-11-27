"""Project-generated multi-instrument scores for local transcription evaluation."""
from __future__ import annotations
from dataclasses import dataclass
from pathlib import Path
from . import builder
from .midi import score_to_midi_bytes

FIXTURE_NAMES = ("pop_backbeat", "overlapping_ranges")


def family_name(track):
    if track["channel"] == 9:
        return "Drums"
    program = track["program"]
    if 32 <= program <= 39:
        return "Bass"
    if 24 <= program <= 31:
        return "Guitar"
    if 0 <= program <= 7:
        return "Keyboard"
    return "Other"


def _notes(track, values):
    return [{"id": builder.note_id(track, str(i), i), "pitch": p, "start_ms": start,
             "duration_ms": duration, "velocity": velocity}
            for i, (p, start, duration, velocity) in enumerate(values)]


def _track(fixture, name, channel, program, values):
    kind = "drums" if channel == 9 else "pitched"
    return {"id": builder.track_id(fixture, name), "name": name, "kind": kind, "channel": channel,
            "program": program, "volume": 100, "pan": 64, "muted": False,
            "notes": _notes(f"{fixture}:{name}", values)}


def fixture_score(name):
    if name not in FIXTURE_NAMES:
        raise ValueError(f"unknown evaluation fixture: {name}")
    bass = [(40, 0, 400, 100), (40, 500, 400, 96), (43, 875, 250, 92),
            (40, 1250, 250, 100), (45, 1500, 500, 94), (40, 2000, 400, 100),
            (43, 2500, 400, 96), (40, 3000, 900, 100), (40, 4000, 400, 100),
            (40, 4500, 400, 96), (45, 5000, 900, 94), (40, 6000, 1800, 100)]
    drums = [(36, 0, 80, 120), (42, 250, 60, 70), (38, 500, 100, 110),
             (42, 750, 60, 72), (36, 1000, 80, 120), (38, 1500, 100, 110),
             (36, 2000, 80, 120), (42, 2250, 60, 70), (38, 2500, 100, 110),
             (42, 2750, 60, 72), (36, 3000, 80, 120), (38, 3500, 100, 110)]
    drums += [(p, start + 4000, duration, velocity) for p, start, duration, velocity in drums]
    guitar = [(52, 0, 900, 72), (56, 0, 900, 70), (59, 0, 900, 68),
              (55, 1000, 375, 74), (59, 1000, 375, 70), (62, 1000, 375, 68),
              (52, 1500, 400, 72), (56, 1500, 400, 70), (59, 1500, 400, 68),
              (52, 2000, 900, 72), (56, 2000, 900, 70), (59, 2000, 900, 68),
              (52, 3000, 375, 72), (56, 3000, 375, 70), (59, 3000, 375, 68)]
    keys = [(60, 1000, 900, 64), (64, 1000, 900, 62), (67, 1000, 900, 60),
            (60, 2000, 250, 64), (64, 2000, 250, 62), (67, 2000, 250, 60),
            (60, 2375, 250, 64), (64, 2375, 250, 62), (67, 2375, 250, 60),
            (60, 2750, 250, 64), (64, 2750, 250, 62), (67, 2750, 250, 60)]
    tracks = [_track(name, "Bass", 0, 33, bass), _track(name, "Guitar", 1, 25, guitar),
              _track(name, "Keyboard", 2, 0, keys), _track(name, "Drums", 9, 0, drums)]
    if name == "overlapping_ranges":
        tracks.append(_track(name, "Strings", 3, 48,
                             [(40, 0, 1900, 45), (47, 0, 1900, 45), (52, 2000, 1900, 45),
                              (40, 4000, 1900, 45), (47, 4000, 1900, 45), (52, 6000, 1900, 45)]))
    score = {"schema_version": 1, "duration_ms": 8000, "ppq": 480,
             "tempos": [{"time_ms": 0, "bpm": 120.0}], "tracks": tracks}
    from karaoke_worker.domain import validate_score
    validate_score(score)
    return score


@dataclass(frozen=True)
class WrittenFixture:
    reference_score: Path
    reference_midi: Path


def write_fixture(name, directory):
    directory = Path(directory)
    directory.mkdir(parents=True, exist_ok=True)
    score = fixture_score(name)
    score_path = directory / "reference.score.json"
    midi_path = directory / "reference.mid"
    from karaoke_worker.contracts import contract_json_dumps
    score_path.write_bytes(contract_json_dumps(score).encode("utf-8"))
    midi_path.write_bytes(score_to_midi_bytes(score))
    return WrittenFixture(score_path, midi_path)


def render_mix(reference_midi, soundfont, output):
    from karaoke_worker.adapters import fluidsynth
    return fluidsynth.render(Path(reference_midi), Path(soundfont), Path(output),
                             timeout=1800.0, cancel_event=None)
