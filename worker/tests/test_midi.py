import io

import mido
import pytest

from karaoke_worker.contracts import ContractError
from karaoke_worker.domain import validate_score
from karaoke_worker.score.midi import midi_bytes_to_score, score_to_midi_bytes
from tests.score_fixtures import note, sample_score, track


def _parse(data: bytes) -> mido.MidiFile:
    return mido.MidiFile(file=io.BytesIO(data))


def _midi_bytes(messages):
    mid = mido.MidiFile(ticks_per_beat=480)
    midi_track = mido.MidiTrack()
    midi_track.extend(messages)
    midi_track.append(mido.MetaMessage("end_of_track", time=0))
    mid.tracks.append(midi_track)
    output = io.BytesIO()
    mid.save(file=output)
    return output.getvalue()


def _absolute(track):
    tick, out = 0, []
    for msg in track:
        tick += msg.time
        out.append((tick, msg))
    return out


def _named(mid, name):
    for t in mid.tracks:
        if any(m.is_meta and m.type == "track_name" and m.name == name for m in t):
            return t
    raise AssertionError(f"no track {name}")


def test_midi_header_ppq_tempo_track_and_one_track_per_unmuted_track():
    mid = _parse(score_to_midi_bytes(sample_score()))
    assert mid.type == 1 and mid.ticks_per_beat == 480
    assert len(mid.tracks) == 1 + 3  # tempo track + bass, keys, drums (vocals muted)
    tempo = [(tick, m.tempo) for tick, m in _absolute(mid.tracks[0]) if m.type == "set_tempo"]
    assert tempo == [(0, 500000), (1920, 1000000)]
    for t in mid.tracks:
        assert t[-1].type == "end_of_track"
        assert sum(1 for m in t if m.type == "end_of_track") == 1


def test_note_off_precedes_note_on_at_equal_ticks():
    keys = _absolute(_named(_parse(score_to_midi_bytes(sample_score())), "Keys"))
    at_240 = [(m.type, m.note) for tick, m in keys if tick == 240 and m.type in ("note_on", "note_off")]
    assert at_240 == [("note_off", 60), ("note_on", 60)]
    for tick, m in keys:
        if m.type == "note_on":
            assert m.velocity >= 1  # never a velocity-0 note-off in disguise


def test_events_sorted_by_tick_priority_and_pitch():
    keys = _absolute(_named(_parse(score_to_midi_bytes(sample_score())), "Keys"))
    at_0 = [(m.type, m.note) for tick, m in keys if tick == 0 and m.type == "note_on"]
    assert at_0 == [("note_on", 60), ("note_on", 64)]


def test_drums_use_channel_nine_and_controls_are_written():
    mid = _parse(score_to_midi_bytes(sample_score()))
    drums = _named(mid, "Drums")
    assert {m.channel for m in drums if hasattr(m, "channel")} == {9}
    bass = _named(mid, "Bass")
    programs = [m.program for m in bass if m.type == "program_change"]
    controls = {m.control: m.value for m in bass if m.type == "control_change"}
    assert programs == [33] and controls == {7: 110, 10: 40}
    assert {m.channel for m in bass if hasattr(m, "channel")} == {0}


def test_muted_tracks_emit_no_sounding_notes():
    mid = _parse(score_to_midi_bytes(sample_score()))
    assert not any(m.type == "track_name" and m.name == "Vocals reference" for t in mid.tracks for m in t)
    pitches = {m.note for t in mid.tracks for m in t if m.type == "note_on"}
    assert 72 not in pitches and 74 not in pitches


def test_midi_round_trip_preserves_notes_and_tempos():
    score = sample_score()
    back = midi_bytes_to_score(score_to_midi_bytes(score), duration_ms=score["duration_ms"])
    validate_score(back)
    assert back["tempos"] == score["tempos"]
    unmuted = [t for t in score["tracks"] if not t["muted"]]
    assert [t["name"] for t in back["tracks"]] == [t["name"] for t in unmuted]
    for orig, got in zip(unmuted, back["tracks"]):
        for field in ("kind", "channel", "program", "volume", "pan"):
            assert got[field] == orig[field], field
        key = lambda n: (n["start_ms"], n["pitch"])
        assert [(n["pitch"], n["start_ms"], n["duration_ms"], n["velocity"]) for n in sorted(got["notes"], key=key)] == \
               [(n["pitch"], n["start_ms"], n["duration_ms"], n["velocity"]) for n in sorted(orig["notes"], key=key)]


def test_multiple_tempo_events_survive_round_trip():
    score = sample_score()
    score["tempos"] = [{"time_ms": 0, "bpm": 100.0}, {"time_ms": 1500, "bpm": 150.0}, {"time_ms": 3000, "bpm": 75.0}]
    back = midi_bytes_to_score(score_to_midi_bytes(score), duration_ms=score["duration_ms"])
    assert back["tempos"] == score["tempos"]


def test_off_grid_notes_round_trip_within_one_millisecond_and_never_vanish():
    score = sample_score()
    score["tracks"] = [track("Lead", [note(f"n{i}", 60 + i % 12, 13 * i + 1, 1 + i % 5, 1 + i) for i in range(100)])]
    data = score_to_midi_bytes(score)
    ons = [m for t in _parse(data).tracks for m in t if m.type == "note_on"]
    assert len(ons) == 100
    back = midi_bytes_to_score(data, duration_ms=score["duration_ms"])
    assert len(back["tracks"][0]["notes"]) == 100
    for o, g in zip(sorted(score["tracks"][0]["notes"], key=lambda n: n["start_ms"]), sorted(back["tracks"][0]["notes"], key=lambda n: n["start_ms"])):
        assert abs(o["start_ms"] - g["start_ms"]) <= 1 and g["duration_ms"] >= 1 and o["pitch"] == g["pitch"]


def test_output_bytes_are_deterministic():
    assert score_to_midi_bytes(sample_score()) == score_to_midi_bytes(sample_score())


@pytest.mark.parametrize("mutate", [
    lambda s: s["tracks"][0]["notes"].append(dict(s["tracks"][0]["notes"][0])),  # duplicate note id
    lambda s: s["tracks"][0]["notes"][0].update(start_ms=3900, duration_ms=200),  # outside duration
    lambda s: s["tempos"].append({"time_ms": 1000, "bpm": 90.0}),  # unsorted
    lambda s: s["tempos"].__setitem__(0, {"time_ms": 5, "bpm": 120.0}),  # does not start at 0
    lambda s: s["tempos"][0].update(bpm=500),  # out of range
    lambda s: s["tracks"][2].update(channel=3),  # drums off channel 9
])
def test_invalid_scores_are_rejected_before_export(mutate):
    score = sample_score()
    mutate(score)
    with pytest.raises(ValueError):
        score_to_midi_bytes(score)


@pytest.mark.parametrize("notes", [
    [note("a", 60, 0, 1000), note("b", 60, 250, 250)],  # Nested.
    [note("a", 60, 0, 500), note("b", 60, 250, 500)],   # Crossing.
])
def test_same_pitch_overlapping_notes_are_rejected_before_midi_export(notes):
    score = sample_score()
    score["tracks"] = [track("Lead", notes)]

    with pytest.raises(ContractError) as error:
        score_to_midi_bytes(score)

    assert error.value.path == "$.tracks[0].notes[1].start_ms"
    assert error.value.message == "Same-pitch overlapping notes cannot be exported unambiguously to MIDI"


def test_same_pitch_overlapping_drums_are_rejected_before_midi_export():
    score = sample_score()
    score["tracks"] = [track("Drums", [note("a", 36, 0, 1000), note("b", 36, 250, 250)],
                             kind="drums", channel=9)]

    with pytest.raises(ContractError) as error:
        score_to_midi_bytes(score)

    assert error.value.path == "$.tracks[0].notes[1].start_ms"
    assert error.value.message == "Same-pitch overlapping notes cannot be exported unambiguously to MIDI"


def test_quantization_created_same_pitch_overlap_is_rejected_before_midi_export():
    score = sample_score()
    score["tempos"] = [{"time_ms": 0, "bpm": 20.0}]
    score["tracks"] = [track("Lead", [note("a", 60, 0, 1), note("b", 60, 1, 1)])]

    with pytest.raises(ContractError) as error:
        score_to_midi_bytes(score)

    assert error.value.path == "$.tracks[0].notes[1].start_ms"
    assert error.value.message == "Same-pitch overlapping notes cannot be exported unambiguously to MIDI"


def test_duplicate_unmuted_drum_channels_are_rejected_before_midi_export():
    score = sample_score()
    score["tracks"].append(track("Second Drums", [], kind="drums", channel=9))

    with pytest.raises(ContractError) as error:
        score_to_midi_bytes(score)

    assert error.value.path == "$.tracks[4].channel"
    assert error.value.message == "Unmuted tracks with duplicate MIDI channels cannot be exported safely"


@pytest.mark.parametrize("messages", [
    [  # Nested.
        mido.Message("note_on", channel=0, note=60, velocity=80, time=0),
        mido.Message("note_on", channel=0, note=60, velocity=100, time=0),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=120),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=360),
    ],
    [  # Crossing.
        mido.Message("note_on", channel=0, note=60, velocity=80, time=0),
        mido.Message("note_on", channel=0, note=60, velocity=100, time=120),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=120),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=240),
    ],
])
def test_midi_reader_rejects_ambiguous_same_pitch_overlaps(messages):
    with pytest.raises(ValueError) as error:
        midi_bytes_to_score(_midi_bytes(messages), duration_ms=2000)

    assert str(error.value) == "Same-pitch overlapping notes cannot be imported unambiguously from MIDI"


def test_midi_reader_allows_nonoverlapping_attacks_and_zero_velocity_closure():
    data = _midi_bytes([
        mido.Message("note_on", channel=0, note=60, velocity=80, time=0),
        mido.Message("note_on", channel=0, note=60, velocity=0, time=480),
        mido.Message("note_on", channel=0, note=60, velocity=90, time=0),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=480),
    ])

    score = midi_bytes_to_score(data, duration_ms=2000)

    assert [(item["start_ms"], item["duration_ms"], item["velocity"])
            for item in score["tracks"][0]["notes"]] == [(0, 500, 80), (500, 500, 90)]
