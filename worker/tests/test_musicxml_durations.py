"""MusicXML export of arbitrary canonical durations (regressions and properties)."""

import random
from fractions import Fraction

import pytest
from music21 import converter, note as m21note, stream
from music21.musicxml.m21ToXml import GeneralObjectExporter

from karaoke_worker.adapters.base import StageError
from karaoke_worker.score import musicxml
from karaoke_worker.score.musicxml import score_to_musicxml_bytes
from karaoke_worker.score.timing import Tempo, quarters_to_ms
from tests.score_fixtures import note, track


def _score(duration_ms, tempos, notes_by_track):
    tracks = []
    for i, notes in enumerate(notes_by_track):
        drums = i == 2
        tracks.append(track(f"T{i}", notes, kind="drums" if drums else "pitched", channel=9 if drums else i))
    return {"schema_version": 1, "duration_ms": duration_ms, "ppq": 480,
            "tempos": [{"time_ms": t, "bpm": b} for t, b in tempos], "tracks": tracks}


def _tied_spans(part):
    """(start, end) quarter spans of sounding notes, joining tied pieces per voice and pitch.

    music21's ``stripTies`` pairs ties across voices, so it cannot be used
    when overlapping notes in different voices cross a barline together.
    """
    spans, open_ties = [], {}
    for measure in part.getElementsByClass(stream.Measure):
        m_offset = Fraction(measure.offset)
        voices = list(measure.voices) or [measure]
        for voice in voices:
            for n in voice.notes:
                key = (voice.id if voice is not measure else "1",
                       n.displayPitch().midi if isinstance(n, m21note.Unpitched) else n.pitch.midi)
                start = m_offset + Fraction(n.offset)
                end = start + Fraction(n.quarterLength)
                kind = n.tie.type if n.tie else None
                if kind in ("stop", "continue"):
                    first = open_ties.pop(key)
                    if kind == "continue":
                        open_ties[key] = first
                    else:
                        spans.append((first, end))
                    continue
                if kind == "start":
                    open_ties[key] = start
                else:
                    spans.append((start, end))
    assert not open_ties
    return spans


def _check_timing(score):
    data = score_to_musicxml_bytes(score)
    tempos = [Tempo(t["time_ms"], float(t["bpm"])) for t in score["tempos"]]
    parsed = converter.parse(data, format="musicxml", forceSource=True)
    assert len(parsed.parts) == len(score["tracks"])
    for part, canonical in zip(parsed.parts, score["tracks"]):
        got = [(quarters_to_ms(s, tempos), quarters_to_ms(e, tempos)) for s, e in _tied_spans(part)]
        want = [(n["start_ms"], n["start_ms"] + n["duration_ms"]) for n in canonical["notes"]]
        assert len(got) == len(want)
        for (gs, ge), (ws, we) in zip(sorted(got), sorted(want)):
            assert abs(gs - ws) <= 1 and abs(ge - we) <= 1, ((gs, ge), (ws, we))
    return data


def test_reviewer_reproducer_exports_with_exact_timing():
    score = _score(30000, [(0, 97.531)], [[
        {"id": "a7a9fb46-7e57-5f2c-9d4e-6c0d1f3e2a11", "pitch": 59, "start_ms": 28989, "duration_ms": 185, "velocity": 43},
        {"id": "b7a9fb46-7e57-5f2c-9d4e-6c0d1f3e2a12", "pitch": 56, "start_ms": 29185, "duration_ms": 223, "velocity": 49},
    ]])
    _check_timing(score)


def test_rest_of_one_56th_then_note_of_29_80ths_exports():
    m = stream.Measure(number=1)
    v = stream.Voice(id="1")
    sounds = []
    v.append(m21note.Rest(duration=musicxml._duration(Fraction(1, 56))))
    n = m21note.Note(60)
    n.duration = musicxml._duration(Fraction(29, 80))
    v.append(n)
    v.append(m21note.Rest(duration=musicxml._duration(4 - Fraction(1, 56) - Fraction(29, 80))))
    m.insert(0, v)
    p = stream.Part()
    p.append(m)
    s = stream.Score()
    s.insert(0, p)
    data = GeneralObjectExporter(s).parse()
    back = converter.parse(data, format="musicxml", forceSource=True).parts[0].flatten()
    notes = list(back.notes)
    assert len(notes) == 1 and Fraction(notes[0].offset) == Fraction(1, 56) and Fraction(notes[0].quarterLength) == Fraction(29, 80)
    assert sum(Fraction(e.quarterLength) for e in back.notesAndRests) == 4


@pytest.mark.parametrize("length", [Fraction(1, 56), Fraction(29, 80), Fraction(1, 10080), Fraction(10079, 10080),
                                    Fraction(4), Fraction(3, 7), Fraction(1234, 10080), Fraction(5, 3)])
def test_isolated_durations_have_exact_length(length):
    d = musicxml._duration(length)
    assert Fraction(d.quarterLength) == length
    # Either a plain named (optionally dotted) value, or one quarter with an explicit exact tuplet ratio.
    assert (not d.tuplets and d.type in musicxml._NAMED) or (d.type == "quarter" and len(d.tuplets) == 1)


def test_inconsistent_duration_is_a_value_error_not_an_assertion():
    with pytest.raises(ValueError):
        musicxml._duration(Fraction(0))
    with pytest.raises(ValueError):
        musicxml._duration(Fraction(-1, 3))


def test_music21_export_failures_become_structured_stage_errors(monkeypatch):
    from music21.musicxml.xmlObjects import MusicXMLExportException

    class Boom:
        def __init__(self, *a, **k):
            pass

        def parse(self):
            raise MusicXMLExportException("internal /secret/path detail")
    monkeypatch.setattr(musicxml, "GeneralObjectExporter", Boom)
    with pytest.raises(StageError) as e:
        score_to_musicxml_bytes(_score(1000, [(0, 120.0)], [[note("x", 60, 0, 100)]]))
    assert (e.value.code, e.value.retryable) == ("invalid_output", False)
    assert "secret" not in e.value.message


BPMS = (20.0, 61.7, 97.531, 120.0, 133.333, 400.0)


def _random_case(rng, max_notes, duration_ms):
    tempos = [(0, rng.choice(BPMS))]
    for t in sorted(rng.sample(range(1, duration_ms - 1), rng.randint(0, 2))):
        tempos.append((t, rng.choice(BPMS)))
    tracks = []
    for t in range(3):
        count = rng.randint(0, max_notes)
        choices = (36, 38, 42, 45, 46) if t == 2 else tuple(range(21, 109))
        next_free = {}
        notes = []
        attempts = 0
        while len(notes) < count and attempts < count * 20:
            attempts += 1
            pitch = rng.choice(choices)
            earliest = next_free.get(pitch, 0)
            if earliest >= duration_ms - 1:
                continue
            start = rng.randrange(earliest, duration_ms - 1)
            dur = rng.randint(1, min(duration_ms - start, rng.choice((5, 60, 400, 3000))))
            i = len(notes)
            notes.append(note(f"r{t}-{i}-{start}-{dur}", pitch, start, dur, rng.randint(1, 127)))
            # At 20 BPM one PPQ480 tick is 6.25 ms. A 10 ms gap keeps repeated
            # pitches unambiguous after rounding without removing repetitions.
            next_free[pitch] = start + dur + 10
        tracks.append(notes)
    return _score(duration_ms, tempos, tracks)


@pytest.mark.parametrize("seed", range(120))
def test_property_random_scores_export_with_timing_within_one_ms(seed):
    rng = random.Random(seed)
    _check_timing(_random_case(rng, max_notes=6, duration_ms=rng.choice((3000, 9000, 20000))))


def test_property_dense_bounded_case():
    rng = random.Random(9001)
    score = _random_case(rng, max_notes=60, duration_ms=30000)
    drum_pitches = [item["pitch"] for item in score["tracks"][2]["notes"]]
    assert len(drum_pitches) > 5
    assert len(set(drum_pitches)) < len(drum_pitches)
    _check_timing(score)
