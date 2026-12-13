import copy
import time

import pytest

from karaoke_worker.score import stem_presets as sp


def n(pitch, start, dur, vel=90):
    return {"pitch": pitch, "start_ms": start, "duration_ms": dur, "velocity": vel}


def test_monophonic_keeps_the_loudest_and_truncates_by_a_louder_later_note():
    out = sp.monophonic([n(40, 0, 500, 60), n(52, 100, 200, 40), n(43, 300, 400, 100)])
    assert out == [n(40, 0, 300, 60), n(43, 300, 400, 100)]


def test_octave_slip_between_neighbours_is_folded_back():
    out = sp.fix_octaves([n(40, 0, 400), n(52, 400, 100), n(41, 500, 400)])
    assert [x["pitch"] for x in out] == [40, 40, 41]


def test_long_octave_jump_is_kept():
    out = sp.fix_octaves([n(40, 0, 400), n(52, 400, 300), n(41, 700, 400)])
    assert [x["pitch"] for x in out] == [40, 52, 41]


def test_cap_polyphony_drops_the_quietest():
    notes = [n(60 + i, 0, 1000, 50 + i) for i in range(8)]
    out = sp.cap_polyphony(notes, 6)
    assert sorted(x["pitch"] for x in out) == [62, 63, 64, 65, 66, 67]


def test_apply_bass_and_other_presets_report_removals():
    bass, warnings = sp.apply("bass", [n(40, 0, 500, 60), n(52, 100, 200, 40)])
    assert bass == [n(40, 0, 500, 60)] and warnings[0]["code"] == "notes_filtered"
    other, _ = sp.apply("other", [n(60, 0, 500, 10), n(64, 0, 500, 90)])
    assert other == [n(64, 0, 500, 90)]


def test_presets_are_described_for_provenance():
    d = sp.describe()
    assert d["version"] == sp.STEM_PRESETS_VERSION and set(d["stems"]) == {"bass", "guitar", "piano", "other", "vocals"}


def test_apply_does_not_mutate_its_input():
    notes = [n(60, 0, 500, 90), n(61, 100, 500, 80), n(40, 0, 500, 60), n(52, 100, 200, 40)]
    before = copy.deepcopy(notes)
    for stem in sp.PRESETS:
        sp.apply(stem, notes)
    assert notes == before


def test_notes_keep_extra_keys():
    note = dict(n(40, 0, 500, 60), id="x", source="bp")
    out, warnings = sp.apply("bass", [note])
    assert out == [note] and warnings == []
    assert sp.apply("guitar", [note])[0] == [note]


def test_unknown_stem_raises_key_error():
    with pytest.raises(KeyError):
        sp.apply("kazoo", [])


def test_cap_polyphony_on_many_overlapping_notes_is_fast():
    notes = [n(30 + i % 60, i * 5, 20000, 30 + i % 90) for i in range(2000)]
    start = time.perf_counter()
    out = sp.cap_polyphony(notes, 6)
    assert time.perf_counter() - start < 2.0
    for x in out:
        active = [y for y in out if y["start_ms"] <= x["start_ms"] < y["start_ms"] + y["duration_ms"]]
        assert len(active) <= 6


def test_cap_polyphony_equal_velocity_new_note_does_not_cut_an_active_one():
    active = [n(60 + i, 0, 1000, 70) for i in range(6)]
    out = sp.cap_polyphony([*active, n(90, 500, 300, 70)], 6)
    assert out == active  # only a louder note may cut off a sounding one
