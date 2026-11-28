from types import SimpleNamespace

import mido
import pytest

from karaoke_worker.adapters.base import StageError
from karaoke_worker.score import model_midi
from karaoke_worker.score.model_draft import SourceInstrument, group_sources, read_model_midi


def note(pitch=40, start=0, duration=100, velocity=80):
    return {"pitch": pitch, "start_ms": start, "duration_ms": duration, "velocity": velocity}


def source(channel, program, index, notes=None):
    return SourceInstrument(channel, program, index, [note()] if notes is None else list(notes))


def _write_midi(path, messages, *, ppq=model_midi.PPQ, tempo=None):
    mid = mido.MidiFile(ticks_per_beat=ppq)
    if tempo is not None:
        header = mido.MidiTrack()
        header.append(mido.MetaMessage("set_tempo", tempo=tempo, time=0))
        mid.tracks.append(header)
    track = mido.MidiTrack()
    track.extend(messages)
    mid.tracks.append(track)
    mid.save(path)


def test_sources_are_sorted_and_drums_merge_without_note_loss():
    sources = [
        source(9, 0, 2, [note(pitch=38)]),
        source(4, 33, 1),
        source(9, 20, 0, [note(pitch=36)]),
        source(1, 25, 3, [note(pitch=52)]),
    ]

    groups, warnings = group_sources(sources)

    assert [group.role for group in groups] == ["source:3:1:25", "source:1:4:33", "drums"]
    assert [group.channel for group in groups] == [0, 1, 9]
    assert [group.program for group in groups] == [25, 33, 0]
    assert [group.name for group in groups] == ["Acoustic Guitar (steel)", "Electric Bass (finger)", "Drums"]
    assert [item["pitch"] for item in groups[-1].notes] == [36, 38]
    assert sum(len(group.notes) for group in groups) == 4
    assert warnings == []


def test_sixteen_sources_collapse_by_gm_family_and_warn():
    channels = [0, 1, 2, 3, 4, 5, 6, 7, 8, 10, 11, 12, 13, 14, 15, 0]
    sources = [source(channel, 32 if index % 2 else 25, index)
               for index, channel in enumerate(channels)]

    groups, warnings = group_sources(sources)

    assert [group.name for group in groups if group.kind == "pitched"] == ["Guitar", "Bass"]
    assert [group.role for group in groups if group.kind == "pitched"] == ["family:3", "family:4"]
    assert sum(len(group.notes) for group in groups) == 16
    assert groups[-1].kind == "drums" and groups[-1].notes == []
    assert [warning["code"] for warning in warnings] == ["instrument_tracks_merged"]


def test_all_sixteen_families_overflow_to_other_without_losing_notes():
    channels = [0, 1, 2, 3, 4, 5, 6, 7, 8, 10, 11, 12, 13, 14, 15, 0]
    programs = [0, 8, 16, 24, 32, 40, 48, 56, 64, 72, 80, 88, 96, 104, 112, 120]
    sources = [source(channel, program, index) for index, (channel, program) in enumerate(zip(channels, programs))]

    groups, warnings = group_sources(sources)
    pitched = [group for group in groups if group.kind == "pitched"]

    assert len(pitched) == 15
    assert (pitched[-1].name, pitched[-1].program, pitched[-1].role) == ("Other", 0, "other-overflow")
    assert len(pitched[-1].notes) == 2
    assert sum(len(group.notes) for group in pitched) == 16
    assert [warning["code"] for warning in warnings] == ["instrument_tracks_merged"]


def test_raw_midi_requires_one_channel_and_program_per_track(tmp_path):
    path = tmp_path / "mixed-channels.mid"
    _write_midi(path, [
        mido.Message("note_on", channel=0, note=60, velocity=80, time=0),
        mido.Message("note_off", channel=1, note=60, velocity=0, time=220),
    ])

    with pytest.raises(StageError) as error:
        read_model_midi(path, duration_ms=2000)

    assert (error.value.code, error.value.retryable) == ("invalid_output", False)


@pytest.mark.parametrize("ppq,tempo", [(480, None), (model_midi.PPQ, 400000)])
def test_raw_midi_rejects_unexpected_timing_format(tmp_path, ppq, tempo):
    path = tmp_path / "unexpected-timing.mid"
    _write_midi(path, [mido.Message("program_change", channel=0, program=0, time=0)], ppq=ppq, tempo=tempo)

    with pytest.raises(StageError) as error:
        read_model_midi(path, duration_ms=2000)

    assert (error.value.code, error.value.retryable) == ("invalid_output", False)


def test_raw_midi_rejects_multiple_program_identities_in_one_track(tmp_path):
    path = tmp_path / "mixed-programs.mid"
    _write_midi(path, [
        mido.Message("program_change", channel=0, program=25, time=0),
        mido.Message("note_on", channel=0, note=60, velocity=80, time=0),
        mido.Message("program_change", channel=0, program=33, time=110),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=110),
    ])

    with pytest.raises(StageError) as error:
        read_model_midi(path, duration_ms=2000)

    assert (error.value.code, error.value.retryable) == ("invalid_output", False)


def test_raw_midi_rejects_program_change_after_note_off(tmp_path):
    path = tmp_path / "program-after-note-off.mid"
    _write_midi(path, [
        mido.Message("note_on", channel=0, note=60, velocity=80, time=0),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=220),
        mido.Message("program_change", channel=0, program=33, time=0),
    ])

    with pytest.raises(StageError) as error:
        read_model_midi(path, duration_ms=2000)

    assert (error.value.code, error.value.retryable) == ("invalid_output", False)
    assert error.value.message == "MR-MT3 raw MIDI track has mixed programs"


def test_raw_midi_rejects_program_change_while_note_is_open(tmp_path):
    path = tmp_path / "program-during-note.mid"
    _write_midi(path, [
        mido.Message("note_on", channel=0, note=60, velocity=80, time=0),
        mido.Message("program_change", channel=0, program=33, time=110),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=110),
    ])

    with pytest.raises(StageError) as error:
        read_model_midi(path, duration_ms=2000)

    assert (error.value.code, error.value.retryable) == ("invalid_output", False)
    assert error.value.message == "MR-MT3 raw MIDI track has mixed programs"


def test_raw_midi_accepts_repeated_identical_program_changes(tmp_path):
    path = tmp_path / "repeated-program.mid"
    _write_midi(path, [
        mido.Message("program_change", channel=0, program=25, time=0),
        mido.Message("note_on", channel=0, note=60, velocity=80, time=0),
        mido.Message("program_change", channel=0, program=25, time=110),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=110),
        mido.Message("program_change", channel=0, program=25, time=0),
    ])

    sources, warnings = read_model_midi(path, duration_ms=2000)

    assert sources == [SourceInstrument(0, 25, 0, [note(pitch=60, start=0, duration=500)])]
    assert warnings == []


def test_raw_midi_accepts_explicit_default_program_after_notes(tmp_path):
    path = tmp_path / "default-program-after-note.mid"
    _write_midi(path, [
        mido.Message("note_on", channel=0, note=60, velocity=80, time=0),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=220),
        mido.Message("program_change", channel=0, program=0, time=0),
    ])

    sources, warnings = read_model_midi(path, duration_ms=2000)

    assert sources == [SourceInstrument(0, 0, 0, [note(pitch=60, start=0, duration=500)])]
    assert warnings == []


def test_application_owned_raw_midi_preserves_program_channel_and_timing(tmp_path):
    sequence = SimpleNamespace(notes=[
        SimpleNamespace(pitch=60, start_time=0.25, end_time=0.75,
                        velocity=80, program=33, is_drum=False),
    ])
    path = tmp_path / "raw.mid"
    path.write_bytes(model_midi.note_sequence_to_midi_bytes(sequence))

    sources, warnings = read_model_midi(path, duration_ms=2000)

    assert warnings == []
    assert len(sources) == 1
    parsed = sources[0]
    assert (parsed.channel, parsed.program, parsed.original_index) == (0, 33, 1)
    assert parsed.notes == [note(pitch=60, start=250, duration=500, velocity=80)]


def test_unterminated_open_notes_produce_notes_rejected_warning(tmp_path):
    path = tmp_path / "unterminated.mid"
    _write_midi(path, [
        mido.Message("program_change", channel=4, program=25, time=0),
        mido.Message("note_on", channel=4, note=60, velocity=80, time=0),
        mido.Message("note_on", channel=4, note=64, velocity=90, time=110),
    ])

    sources, warnings = read_model_midi(path, duration_ms=2000)

    assert sources == [SourceInstrument(4, 25, 0, [])]
    assert warnings == [{"code": "notes_rejected", "message": "2 unterminated raw MIDI note(s) were dropped"}]


def test_unmatched_note_off_does_not_fabricate_a_note(tmp_path):
    path = tmp_path / "unmatched-off.mid"
    _write_midi(path, [mido.Message("note_off", channel=2, note=60, velocity=0, time=220)])

    sources, warnings = read_model_midi(path, duration_ms=2000)

    assert sources == [SourceInstrument(2, 0, 0, [])]
    assert warnings == []


def test_reader_sorts_notes_deterministically_and_copies_group_notes(tmp_path):
    path = tmp_path / "sorting.mid"
    _write_midi(path, [
        mido.Message("program_change", channel=0, program=0, time=0),
        mido.Message("note_on", channel=0, note=64, velocity=80, time=0),
        mido.Message("note_off", channel=0, note=64, velocity=0, time=220),
        mido.Message("note_on", channel=0, note=60, velocity=90, time=0),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=220),
        mido.Message("note_on", channel=0, note=60, velocity=70, time=0),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=220),
    ])

    sources, _ = read_model_midi(path, duration_ms=2000)
    groups, _ = group_sources(sources)

    assert [(item["start_ms"], item["pitch"], item["duration_ms"], item["velocity"]) for item in groups[0].notes] == [
        (0, 64, 500, 80),
        (500, 60, 500, 90),
        (1000, 60, 500, 70),
    ]
    original = dict(sources[0].notes[0])
    groups[0].notes[0]["pitch"] = 99
    assert sources[0].notes[0] == original
