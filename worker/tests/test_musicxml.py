import pytest
from music21 import converter, note as m21note, tempo as m21tempo

from karaoke_worker.score.musicxml import score_to_musicxml_bytes
from tests.score_fixtures import sample_score


def _parse(data: bytes):
    return converter.parse(data, format="musicxml", forceSource=True)


def _sounding(part):
    return list(part.stripTies().flatten().notes)


def test_musicxml_preserves_note_counts_pitches_and_instruments():
    score = sample_score()
    parsed = _parse(score_to_musicxml_bytes(score))
    parts = list(parsed.parts)
    assert [p.partName for p in parts] == ["Bass", "Keys", "Drums"]  # muted vocals not exported

    bass, keys, drums = (_sounding(p) for p in parts)
    assert sorted(n.pitch.midi for n in bass) == [40, 43, 45]
    assert sorted(n.pitch.midi for n in keys) == [60, 60, 64, 67]
    assert len(drums) == 2 and all(isinstance(n, m21note.Unpitched) for n in drums)
    assert sorted(n.displayPitch().midi for n in drums) == [36, 38]

    bass_inst = parts[0].getInstrument()
    assert bass_inst.midiProgram == 33 and bass_inst.midiChannel == 0
    assert parts[2].getInstrument().midiChannel == 9


def test_musicxml_offsets_follow_the_tempo_map():
    parsed = _parse(score_to_musicxml_bytes(sample_score()))
    bass = _sounding(parsed.parts[0])
    # 0 ms, 500 ms (one beat at 120 bpm) and 2000 ms (4 beats); 1000 ms at 60 bpm is one beat.
    assert [(float(n.offset), float(n.quarterLength)) for n in sorted(bass, key=lambda n: n.offset)] == [(0.0, 1.0), (1.0, 1.0), (4.0, 1.0)]
    marks = [(float(m.getOffsetInHierarchy(parsed)), m.number) for m in parsed.recurse().getElementsByClass(m21tempo.MetronomeMark)]
    assert (0.0, 120) in marks and (4.0, 60) in marks


def test_musicxml_output_is_deterministic_and_utf8():
    a, b = score_to_musicxml_bytes(sample_score()), score_to_musicxml_bytes(sample_score())
    assert a == b
    assert a.decode("utf-8").startswith("<?xml")


def test_musicxml_names_survive_in_utf8():
    score = sample_score()
    score["tracks"][0]["name"] = "Бас"
    parsed = _parse(score_to_musicxml_bytes(score))
    assert parsed.parts[0].partName == "Бас"


def test_score_without_sounding_tracks_still_exports_valid_musicxml():
    score = sample_score()
    for t in score["tracks"]:
        t["muted"] = True
    parsed = _parse(score_to_musicxml_bytes(score))
    assert sum(len(_sounding(p)) for p in parsed.parts) == 0


def test_invalid_score_is_rejected_before_export():
    score = sample_score()
    score["tracks"][0]["notes"][0]["start_ms"] = 3999
    with pytest.raises(ValueError):
        score_to_musicxml_bytes(score)


# ---- exact timing (no musical grid) ----

from fractions import Fraction  # noqa: E402

from karaoke_worker.score.timing import Tempo, quarters_to_ms  # noqa: E402
from tests.score_fixtures import note, track  # noqa: E402


def off_grid_score():
    """Off-grid starts/durations, a tempo change mid-note, overlaps, barline crossings, a 1 ms note."""
    return {
        "schema_version": 1, "duration_ms": 9000, "ppq": 480,
        "tempos": [{"time_ms": 0, "bpm": 97.531}, {"time_ms": 1333, "bpm": 61.7}, {"time_ms": 5003, "bpm": 23.0}],
        "tracks": [
            track("Lead", [note("o1", 60, 7, 389), note("o2", 62, 401, 1), note("o3", 64, 1290, 97),
                           note("o4", 65, 1300, 3333), note("o5", 67, 1301, 11), note("o6", 69, 4999, 3001),
                           note("o7", 71, 8997, 3)], channel=0, program=0),
            track("Drums", [note("d1", 36, 13, 80), note("d2", 38, 2711, 80), note("d3", 45, 5005, 79)],
                  kind="drums", channel=9),
        ],
    }


def _ms(part_note, tempos):
    start = quarters_to_ms(Fraction(part_note.offset), tempos)
    end = quarters_to_ms(Fraction(part_note.offset) + Fraction(part_note.quarterLength), tempos)
    return start, end - start


@pytest.mark.parametrize("make", [off_grid_score, sample_score])
def test_musicxml_preserves_canonical_timing_within_one_millisecond(make):
    score = make()
    tempos = [Tempo(t["time_ms"], float(t["bpm"])) for t in score["tempos"]]
    parsed = _parse(score_to_musicxml_bytes(score))
    sounding = [t for t in score["tracks"] if not t["muted"]]
    assert len(parsed.parts) == len(sounding)
    for part, canonical in zip(parsed.parts, sounding):
        got = sorted((n.displayPitch().midi if isinstance(n, m21note.Unpitched) else n.pitch.midi, *_ms(n, tempos))
                     for n in _sounding(part))
        want = sorted((n["pitch"], n["start_ms"], n["duration_ms"]) for n in canonical["notes"])
        assert len(got) == len(want)
        for (gp, gs, gd), (wp, ws, wd) in zip(got, want):
            assert gp == wp
            assert abs(gs - ws) <= 1, (wp, gs, ws)
            assert abs((gs + gd) - (ws + wd)) <= 1 and abs(gd - wd) <= 1, (wp, gd, wd)


def test_musicxml_tempo_marks_sit_at_exact_tempo_change_positions():
    score = off_grid_score()
    tempos = [Tempo(t["time_ms"], float(t["bpm"])) for t in score["tempos"]]
    parsed = _parse(score_to_musicxml_bytes(score))
    marks = sorted((quarters_to_ms(Fraction(m.getOffsetInHierarchy(parsed)), tempos), m.number)
                   for m in parsed.recurse().getElementsByClass(m21tempo.MetronomeMark))
    assert [b for _, b in marks] == [97.531, 61.7, 23.0]
    assert all(abs(ms - t["time_ms"]) <= 1 for (ms, _), t in zip(marks, score["tempos"]))


def test_off_grid_musicxml_is_deterministic():
    assert score_to_musicxml_bytes(off_grid_score()) == score_to_musicxml_bytes(off_grid_score())
