from types import SimpleNamespace
import mido
import numpy as np
import pytest

from karaoke_worker.score import model_midi


def test_decode_keeps_programs_and_drum_flags():
    sequence = SimpleNamespace(notes=[SimpleNamespace(pitch=40, start_time=0.0, end_time=0.4,
                                                     velocity=100, program=33, is_drum=False)])
    captured = {}
    def decode(predictions, codec):
        captured["predictions"] = predictions
        assert len(predictions) == 1 and predictions[0]["start_time"] == 0.25
        assert np.array_equal(predictions[0]["est_tokens"], np.array([1, 2]))
        assert codec == "codec"
        return sequence, 2, 3
    outputs = {"tokens": np.array([[1, 2, -1]]), "frame_times": np.array([[0.25, 0.35]])}
    decoded, invalid, dropped = model_midi.decode_note_sequence(outputs, "codec", decode)
    assert decoded is sequence and (invalid, dropped) == (2, 3)


def test_decode_rejects_incomplete_batches():
    calls = []

    def decode(predictions, codec):
        calls.append(predictions)
        return SimpleNamespace(notes=[]), 0, 0

    outputs = {"tokens": np.array([[1], [2]]), "frame_times": np.array([[0.0]])}
    with pytest.raises(ValueError):
        model_midi.decode_note_sequence(outputs, "codec", decode)
    assert calls == []


def test_raw_midi_has_separate_program_tracks_and_real_durations():
    sequence = SimpleNamespace(notes=[
        SimpleNamespace(pitch=60, start_time=0.0, end_time=0.5, velocity=80, program=0, is_drum=False),
        SimpleNamespace(pitch=40, start_time=0.25, end_time=0.75, velocity=90, program=33, is_drum=False),
        SimpleNamespace(pitch=38, start_time=0.5, end_time=0.51, velocity=110, program=0, is_drum=True),
    ])
    raw = model_midi.note_sequence_to_midi_bytes(sequence)
    mid = mido.MidiFile(file=__import__("io").BytesIO(raw))
    pitched = []
    drum_onsets = []
    drum_offsets = []
    for track in mid.tracks:
        absolute = 0
        programs = {m.program for m in track if m.type == "program_change"}
        channels = {m.channel for m in track if hasattr(m, "channel")}
        onsets = []
        offsets = []
        for message in track:
            absolute += message.time
            if message.type == "note_on" and message.velocity:
                onsets.append((absolute, message.note))
            elif message.type == "note_off":
                offsets.append((absolute, message.note))
        if channels == {9}:
            drum_onsets.extend(onsets)
            drum_offsets.extend(offsets)
        elif onsets:
            pitched.append((programs, onsets, offsets))
    assert len(pitched) == 2
    assert {next(iter(p)): (onsets, offsets) for p, onsets, offsets in pitched} == {
        0: ([(0, 60)], [(220, 60)]),
        33: ([(110, 40)], [(330, 40)]),
    }
    assert drum_onsets == [(220, 38)]
    assert drum_offsets == [(224, 38)]
    assert mid.ticks_per_beat == 220


def test_same_tick_note_off_precedes_note_on_and_zero_length_gets_one_tick():
    sequence = SimpleNamespace(notes=[
        SimpleNamespace(pitch=60, start_time=0.0, end_time=0.25, velocity=80, program=0, is_drum=False),
        SimpleNamespace(pitch=60, start_time=0.25, end_time=0.25, velocity=90, program=0, is_drum=False),
    ])
    raw = model_midi.note_sequence_to_midi_bytes(sequence)
    mid = mido.MidiFile(file=__import__("io").BytesIO(raw))
    track = next(track for track in mid.tracks if any(m.type == "note_on" for m in track))
    absolute = 0
    events = []
    for message in track:
        absolute += message.time
        if message.type in {"note_on", "note_off"}:
            events.append((absolute, message.type))
    assert events == [(0, "note_on"), (110, "note_off"), (110, "note_on"), (111, "note_off")]


def test_invalid_notes_fail_fast_before_midi_output():
    sequence = SimpleNamespace(notes=[SimpleNamespace(pitch=200, start_time=0.0, end_time=1.0,
                                                     velocity=80, program=0, is_drum=False)])
    with pytest.raises(ValueError, match="invalid decoded note"):
        model_midi.note_sequence_to_midi_bytes(sequence)
