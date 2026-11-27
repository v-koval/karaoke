import json
from collections import Counter

import pytest
from karaoke_worker.domain import validate_score
from karaoke_worker.score import evaluation_fixtures as fixtures
from karaoke_worker.score.midi import midi_bytes_to_score


@pytest.mark.parametrize("name", fixtures.FIXTURE_NAMES)
def test_fixture_has_known_instruments_and_valid_notes(name):
    score = fixtures.fixture_score(name)
    validate_score(score)
    assert score["duration_ms"] == 8000
    assert score["tempos"] == [{"time_ms": 0, "bpm": 120.0}]
    families = {fixtures.family_name(t) for t in score["tracks"]}
    assert {"Bass", "Drums", "Guitar", "Keyboard"} <= families
    assert sum(len(t["notes"]) for t in score["tracks"]) >= 20
    assert any(t["kind"] == "drums" and {n["pitch"] for n in t["notes"]} >= {36, 38, 42}
               for t in score["tracks"])


def test_overlapping_ranges_include_other_and_repeated_attacks():
    score = fixtures.fixture_score("overlapping_ranges")
    assert "Other" in {fixtures.family_name(t) for t in score["tracks"]}
    bass = next(t for t in score["tracks"] if t["program"] == 33)
    assert len([n for n in bass["notes"] if n["pitch"] == 40 and n["start_ms"] < 1500]) >= 2


def _note_multiset(track):
    return Counter((n["pitch"], n["start_ms"], n["duration_ms"], n["velocity"])
                   for n in track["notes"])


@pytest.mark.parametrize("name", fixtures.FIXTURE_NAMES)
def test_fixture_midi_round_trip_is_deterministic(name, tmp_path):
    first = fixtures.write_fixture(name, tmp_path / "one")
    second = fixtures.write_fixture(name, tmp_path / "two")
    assert first.reference_midi.read_bytes() == second.reference_midi.read_bytes()
    assert first.reference_score.read_bytes() == second.reference_score.read_bytes()
    expected = fixtures.fixture_score(name)
    assert json.loads(first.reference_score.read_text()) == expected
    back = midi_bytes_to_score(first.reference_midi.read_bytes(), duration_ms=8000)
    assert {t["name"]: _note_multiset(t) for t in back["tracks"]} == {
        t["name"]: _note_multiset(t) for t in expected["tracks"]}


@pytest.mark.slow
def test_fluidsynth_renders_reference_mix(tmp_path):
    import os
    soundfont = os.environ.get("KARAOKE_EVAL_SOUNDFONT")
    if not soundfont:
        pytest.skip("KARAOKE_EVAL_SOUNDFONT is not set")
    sf = pytest.importorskip("soundfile")
    written = fixtures.write_fixture("pop_backbeat", tmp_path)
    wav = fixtures.render_mix(written.reference_midi, soundfont, tmp_path / "working.wav")
    samples, rate = sf.read(wav)
    assert rate == 44100 and len(samples) > 44100 * 7
    assert abs(samples).max() > 0.01
