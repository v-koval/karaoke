import copy
import json
import xml.etree.ElementTree as ET
from types import SimpleNamespace

import mido
import pytest

from karaoke_worker.adapters.base import StageError
from karaoke_worker.domain import validate_score
from karaoke_worker.score import builder, model_midi
from karaoke_worker.score.midi import midi_bytes_to_score, score_to_midi_bytes
from karaoke_worker.score.model_draft import SourceInstrument, build_model_score, group_sources, read_model_midi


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
    sources = [source(channel, 32 if index % 2 else 25, index, [note(pitch=40 + index)])
               for index, channel in enumerate(channels)]

    groups, warnings = group_sources(sources)

    assert [group.name for group in groups if group.kind == "pitched"] == ["Guitar", "Bass"]
    assert [group.role for group in groups if group.kind == "pitched"] == ["family:3", "family:4"]
    assert sum(len(group.notes) for group in groups) == 16
    assert groups[-1].kind == "drums" and groups[-1].notes == []
    assert [warning["code"] for warning in warnings] == ["instrument_tracks_merged"]


def test_merged_gm_family_deduplicates_across_sources_with_one_total_warning():
    channels = [0, 1, 2, 3, 4, 5, 6, 7, 8, 10, 11, 12, 13, 14, 15, 0]
    sources = [
        source(channel, 32 if index % 2 else 25, index,
               [note(pitch=60 if index in (0, 2) else 40 + index)])
        for index, channel in enumerate(channels)
    ]

    groups, warnings = group_sources(sources)

    guitar = next(group for group in groups if group.name == "Guitar")
    assert len(guitar.notes) == 7
    assert sum(len(group.notes) for group in groups) == 15
    assert warnings == [
        {
            "code": "instrument_tracks_merged",
            "message": "MR-MT3 instrument tracks were merged by GM family",
        },
        {"code": "notes_deduplicated", "message": "1 redundant raw MIDI duplicate note(s) were collapsed"},
    ]


def test_all_sixteen_families_overflow_to_other_without_losing_notes():
    channels = [0, 1, 2, 3, 4, 5, 6, 7, 8, 10, 11, 12, 13, 14, 15, 0]
    programs = [0, 8, 16, 24, 32, 40, 48, 56, 64, 72, 80, 88, 96, 104, 112, 120]
    sources = [source(channel, program, index, [note(pitch=40 + index)])
               for index, (channel, program) in enumerate(zip(channels, programs))]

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


def decoded_note(pitch=40, start=0.0, end=0.5, velocity=90, program=33, is_drum=False):
    return SimpleNamespace(pitch=pitch, start_time=start, end_time=end,
                           velocity=velocity, program=program, is_drum=is_drum)


def raw_model_midi(path, notes):
    path.write_bytes(model_midi.note_sequence_to_midi_bytes(SimpleNamespace(notes=notes)))
    return path


def model_score_kwargs(raw_midi, vocal_notes):
    return {
        "seed": "ab" * 32,
        "duration_ms": 1000,
        "tempo_bpm": 120.0,
        "raw_midi": raw_midi,
        "vocal_notes": vocal_notes,
        "model_id": "mr_mt3",
        "checkpoint_sha256": "c" * 64,
    }


def test_model_score_has_stable_model_scoped_ids_and_muted_vocal(tmp_path):
    raw = raw_model_midi(tmp_path / "raw.mid", [decoded_note()])
    kwargs = model_score_kwargs(raw, [note(72)])

    first, first_warnings = build_model_score(**kwargs)
    second, second_warnings = build_model_score(**kwargs)

    assert first == second
    assert first_warnings == second_warnings
    validate_score(first)
    identity = f"{kwargs['seed']}:mr_mt3:{'c' * 64}"
    model, drums, vocal = first["tracks"]
    assert model["id"] == builder.track_id(identity, "source:1:0:33")
    assert model["notes"] == [{
        "id": builder.note_id(identity, "source:1:0:33", 0),
        "pitch": 40, "start_ms": 0, "duration_ms": 500, "velocity": 90,
    }]
    assert drums["id"] == builder.track_id(identity, "drums")
    assert vocal == {
        "id": builder.track_id(identity, "vocals"),
        "name": "Vocal melody (reference)",
        "kind": "pitched",
        "channel": 2,
        "program": 53,
        "volume": builder.DEFAULT_VOLUME,
        "pan": builder.DEFAULT_PAN,
        "muted": True,
        "notes": [{
            "id": builder.note_id(identity, "vocals", 0),
            "pitch": 72, "start_ms": 0, "duration_ms": 100, "velocity": 80,
        }],
    }
    assert all(track["channel"] != 9 for track in first["tracks"] if track["kind"] == "pitched")

    changed_checkpoint, _ = build_model_score(**(kwargs | {"checkpoint_sha256": "d" * 64}))
    changed_model, _ = build_model_score(**(kwargs | {"model_id": "other_model"}))
    for changed in (changed_checkpoint, changed_model):
        assert {track["id"] for track in first["tracks"]}.isdisjoint(
            track["id"] for track in changed["tracks"])
        assert {item["id"] for track in first["tracks"] for item in track["notes"]}.isdisjoint(
            item["id"] for track in changed["tracks"] for item in track["notes"])


def test_empty_model_keeps_drums_and_vocal_with_visible_warnings(tmp_path):
    raw = raw_model_midi(tmp_path / "empty.mid", [])

    score, warnings = build_model_score(**model_score_kwargs(raw, []))

    validate_score(score)
    assert [track["name"] for track in score["tracks"]] == ["Drums", "Vocal melody (reference)"]
    assert warnings == [
        {"code": "notes_empty", "message": "No notes were detected for the Drums track"},
        {"code": "notes_empty", "message": "No notes were detected for the Vocal melody (reference) track"},
    ]


def test_model_score_ids_are_deterministic_under_input_note_order(tmp_path):
    ordered_raw = raw_model_midi(tmp_path / "ordered.mid", [
        decoded_note(),
        decoded_note(pitch=43, start=0.5, end=1.0, velocity=85),
    ])
    reversed_raw = raw_model_midi(tmp_path / "reversed.mid", [
        decoded_note(pitch=43, start=0.5, end=1.0, velocity=85),
        decoded_note(),
    ])
    vocal_notes = [dict(note(60), id="caller-supplied"), note(72, start=500)]

    ordered, ordered_warnings = build_model_score(**model_score_kwargs(ordered_raw, vocal_notes))
    reversed_score, reversed_warnings = build_model_score(
        **model_score_kwargs(reversed_raw, list(reversed(vocal_notes))))

    assert ordered == reversed_score
    assert ordered_warnings == reversed_warnings
    identity = f"{'ab' * 32}:mr_mt3:{'c' * 64}"
    vocal = ordered["tracks"][-1]
    assert [item["id"] for item in vocal["notes"]] == [
        builder.note_id(identity, "vocals", 0),
        builder.note_id(identity, "vocals", 1),
    ]
    assert all(set(item) == {"id", "pitch", "start_ms", "duration_ms", "velocity"}
               for track in ordered["tracks"] for item in track["notes"])


def test_model_score_exports_include_audible_tracks_and_exclude_muted_vocal(tmp_path):
    raw = raw_model_midi(tmp_path / "raw.mid", [decoded_note()])
    score, _ = build_model_score(**model_score_kwargs(raw, [note(72)]))

    paths = builder.write_exports(score, tmp_path / "exports")

    assert json.loads(paths["score"].read_text(encoding="utf-8")) == score
    exported_midi = midi_bytes_to_score(paths["midi"].read_bytes(), duration_ms=1000)
    assert [track["name"] for track in exported_midi["tracks"]] == ["Electric Bass (finger)", "Drums"]
    assert [track["channel"] for track in exported_midi["tracks"]] == [0, 9]
    assert [(item["pitch"], item["velocity"]) for track in exported_midi["tracks"]
            for item in track["notes"]] == [(40, 90)]
    musicxml = paths["musicxml"].read_bytes()
    root = ET.fromstring(musicxml)
    assert [element.text for element in root.iter("part-name")] == ["Electric Bass (finger)", "Drums"]
    assert b"Vocal melody (reference)" not in musicxml


@pytest.mark.parametrize("messages", [
    [  # Nested: A 0-1000, B 0-250.
        mido.Message("note_on", channel=0, note=60, velocity=80, time=0),
        mido.Message("note_on", channel=0, note=60, velocity=100, time=0),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=110),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=330),
    ],
    [  # Crossing: A 0-500, B 250-750.
        mido.Message("note_on", channel=0, note=60, velocity=80, time=0),
        mido.Message("note_on", channel=0, note=60, velocity=100, time=110),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=110),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=220),
    ],
])
def test_model_score_rejects_ambiguous_same_pitch_raw_overlaps(tmp_path, messages):
    raw = tmp_path / "ambiguous.mid"
    _write_midi(raw, messages)

    with pytest.raises(StageError) as error:
        build_model_score(**model_score_kwargs(raw, []))

    assert error.value.code == "invalid_output"
    assert error.value.retryable is False
    assert error.value.message == "MR-MT3 raw MIDI has ambiguous overlapping notes on the same channel and pitch"


def test_exact_duplicate_triplet_deduplicates_at_group_boundary_with_accurate_warning(tmp_path):
    raw = tmp_path / "exact-duplicates.mid"
    _write_midi(raw, [
        mido.Message("program_change", channel=0, program=4, time=0),
        mido.Message("note_on", channel=0, note=69, velocity=127, time=0),
        mido.Message("note_on", channel=0, note=69, velocity=127, time=0),
        mido.Message("note_on", channel=0, note=69, velocity=127, time=0),
        mido.Message("note_off", channel=0, note=69, velocity=0, time=220),
        mido.Message("note_off", channel=0, note=69, velocity=0, time=0),
        mido.Message("note_off", channel=0, note=69, velocity=0, time=0),
    ])
    original_bytes = raw.read_bytes()
    parsed_note = note(pitch=69, duration=500, velocity=127)

    sources, reader_warnings = read_model_midi(raw, duration_ms=2000)
    groups, grouping_warnings = group_sources(sources)

    assert sources == [SourceInstrument(0, 4, 0, [parsed_note, parsed_note, parsed_note])]
    assert reader_warnings == []
    assert len(groups[0].notes) == 1
    assert groups[0].notes == [parsed_note]
    assert grouping_warnings == [{
        "code": "notes_deduplicated",
        "message": "2 redundant raw MIDI duplicate note(s) were collapsed",
    }]
    assert raw.read_bytes() == original_bytes


def test_model_score_real_shaped_duplicate_is_deterministic_and_exports(tmp_path):
    raw = tmp_path / "real-shaped-duplicate.mid"
    mid = mido.MidiFile(ticks_per_beat=model_midi.PPQ)
    mid.tracks.extend(mido.MidiTrack() for _ in range(4))
    track = mido.MidiTrack()
    track.extend([
        mido.Message("program_change", channel=0, program=4, time=0),
        mido.Message("note_on", channel=0, note=69, velocity=127, time=1943),
        mido.Message("note_on", channel=0, note=69, velocity=127, time=0),
        mido.Message("note_off", channel=0, note=69, velocity=0, time=4),
        mido.Message("note_off", channel=0, note=69, velocity=0, time=0),
    ])
    mid.tracks.append(track)
    mid.save(raw)
    original_bytes = raw.read_bytes()
    kwargs = model_score_kwargs(raw, []) | {"duration_ms": 5000}

    first, first_warnings = build_model_score(**kwargs)
    second, second_warnings = build_model_score(**kwargs)

    assert first == second
    assert first_warnings == second_warnings
    validate_score(first)
    identity = f"{kwargs['seed']}:mr_mt3:{'c' * 64}"
    model = next(track for track in first["tracks"] if track["name"] == "Electric Piano 1")
    assert model["notes"] == [{
        "id": builder.note_id(identity, "source:4:0:4", 0),
        "pitch": 69, "start_ms": 4416, "duration_ms": 9, "velocity": 127,
    }]
    assert first_warnings[0] == {
        "code": "notes_deduplicated",
        "message": "1 redundant raw MIDI duplicate note(s) were collapsed",
    }
    paths = builder.write_exports(first, tmp_path / "exports")
    exported = midi_bytes_to_score(paths["midi"].read_bytes(), duration_ms=5000)
    assert [(item["pitch"], item["start_ms"], item["duration_ms"], item["velocity"])
            for track in exported["tracks"] for item in track["notes"]] == [(69, 4416, 9, 127)]
    assert raw.read_bytes() == original_bytes


def test_model_score_deduplicates_separate_drum_sources_and_exports(tmp_path):
    raw = tmp_path / "duplicate-drum-sources.mid"
    mid = mido.MidiFile(ticks_per_beat=model_midi.PPQ)
    for program in (0, 1):
        track = mido.MidiTrack()
        track.extend([
            mido.Message("program_change", channel=9, program=program, time=0),
            mido.Message("note_on", channel=9, note=38, velocity=90, time=0),
            mido.Message("note_off", channel=9, note=38, velocity=0, time=220),
        ])
        mid.tracks.append(track)
    mid.save(raw)
    original_bytes = raw.read_bytes()

    score, warnings = build_model_score(**model_score_kwargs(raw, [note(72)]))

    validate_score(score)
    drums = next(track for track in score["tracks"] if track["kind"] == "drums")
    assert drums["notes"] == [{
        "id": builder.note_id(f"{'ab' * 32}:mr_mt3:{'c' * 64}", "drums", 0),
        "pitch": 38, "start_ms": 0, "duration_ms": 500, "velocity": 90,
    }]
    assert warnings == [{
        "code": "notes_deduplicated",
        "message": "1 redundant raw MIDI duplicate note(s) were collapsed",
    }]
    paths = builder.write_exports(score, tmp_path / "exports")
    exported = midi_bytes_to_score(paths["midi"].read_bytes(), duration_ms=1000)
    assert [(item["pitch"], item["start_ms"], item["duration_ms"], item["velocity"])
            for track in exported["tracks"] for item in track["notes"]] == [(38, 0, 500, 90)]
    assert raw.read_bytes() == original_bytes


@pytest.mark.parametrize("messages", [
    [  # Same onset and offset, but a different velocity is not an exact duplicate.
        mido.Message("note_on", channel=0, note=60, velocity=80, time=0),
        mido.Message("note_on", channel=0, note=60, velocity=81, time=0),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=220),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=0),
    ],
    [  # Equal simultaneous onsets with different offsets remain ambiguous.
        mido.Message("note_on", channel=0, note=60, velocity=80, time=0),
        mido.Message("note_on", channel=0, note=60, velocity=80, time=0),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=220),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=110),
    ],
    [  # Same-tick event interleaving must not bypass the different-offset check.
        mido.Message("note_on", channel=0, note=60, velocity=80, time=0),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=0),
        mido.Message("note_on", channel=0, note=60, velocity=80, time=0),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=220),
    ],
])
def test_raw_midi_rejects_nonidentical_simultaneous_onsets(tmp_path, messages):
    raw = tmp_path / "nonidentical-duplicates.mid"
    _write_midi(raw, messages)

    with pytest.raises(StageError) as error:
        read_model_midi(raw, duration_ms=2000)

    assert (error.value.code, error.value.retryable) == ("invalid_output", False)
    assert error.value.message == "MR-MT3 raw MIDI has ambiguous overlapping notes on the same channel and pitch"


def test_group_deduplication_preserves_touching_and_different_pitch_notes(tmp_path):
    raw = tmp_path / "duplicates-and-neighbors.mid"
    _write_midi(raw, [
        mido.Message("note_on", channel=0, note=60, velocity=80, time=0),
        mido.Message("note_on", channel=0, note=60, velocity=80, time=0),
        mido.Message("note_on", channel=0, note=64, velocity=90, time=0),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=220),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=0),
        mido.Message("note_off", channel=0, note=64, velocity=0, time=0),
        mido.Message("note_on", channel=0, note=60, velocity=70, time=0),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=220),
    ])

    sources, reader_warnings = read_model_midi(raw, duration_ms=2000)
    groups, grouping_warnings = group_sources(sources)

    assert len(sources[0].notes) == 4
    assert reader_warnings == []
    assert groups[0].notes == [
        note(pitch=60, start=0, duration=500, velocity=80),
        note(pitch=64, start=0, duration=500, velocity=90),
        note(pitch=60, start=500, duration=500, velocity=70),
    ]
    assert grouping_warnings == [{
        "code": "notes_deduplicated",
        "message": "1 redundant raw MIDI duplicate note(s) were collapsed",
    }]


def test_raw_midi_allows_nonoverlapping_attacks_and_zero_velocity_closure(tmp_path):
    raw = tmp_path / "repeated.mid"
    _write_midi(raw, [
        mido.Message("note_on", channel=0, note=60, velocity=80, time=0),
        mido.Message("note_on", channel=0, note=60, velocity=0, time=220),
        mido.Message("note_on", channel=0, note=60, velocity=90, time=0),
        mido.Message("note_off", channel=0, note=60, velocity=0, time=220),
    ])

    sources, warnings = read_model_midi(raw, duration_ms=2000)

    assert sources[0].notes == [
        note(pitch=60, start=0, duration=500, velocity=80),
        note(pitch=60, start=500, duration=500, velocity=90),
    ]
    assert warnings == []


def test_unmuted_vocal_channel_conflict_is_rejected_when_edited(tmp_path):
    raw = raw_model_midi(tmp_path / "three-sources.mid", [
        decoded_note(pitch=40, program=0),
        decoded_note(pitch=43, program=25),
        decoded_note(pitch=45, program=33),
    ])
    score, _ = build_model_score(**model_score_kwargs(raw, [note(72)]))

    assert [track["channel"] for track in score["tracks"]] == [0, 1, 2, 9, 2]
    assert score["tracks"][-1]["muted"] is True
    assert score_to_midi_bytes(score)
    edited = copy.deepcopy(score)
    edited["tracks"][-1]["muted"] = False

    with pytest.raises(ValueError) as error:
        validate_score(edited)

    assert error.value.path == "$.tracks[4].channel"
    assert error.value.message == "Unmuted tracks with duplicate MIDI channels cannot be exported safely"
