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
