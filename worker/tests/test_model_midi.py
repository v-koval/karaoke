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


def test_raw_midi_has_separate_program_tracks_and_real_durations():
    sequence = SimpleNamespace(notes=[
        SimpleNamespace(pitch=60, start_time=0.0, end_time=0.5, velocity=80, program=0, is_drum=False),
        SimpleNamespace(pitch=40, start_time=0.25, end_time=0.75, velocity=90, program=33, is_drum=False),
        SimpleNamespace(pitch=38, start_time=0.5, end_time=0.51, velocity=110, program=0, is_drum=True),
    ])
    raw = model_midi.note_sequence_to_midi_bytes(sequence)
    mid = mido.MidiFile(file=__import__("io").BytesIO(raw))
    pitched = []
    drums = []
    for track in mid.tracks:
        absolute = 0
        programs = {m.program for m in track if m.type == "program_change"}
        channels = {m.channel for m in track if hasattr(m, "channel")}
        onsets = []
        for message in track:
            absolute += message.time
            if message.type == "note_on" and message.velocity:
                onsets.append((absolute, message.note))
        if channels == {9}:
            drums.extend(onsets)
        elif onsets:
            pitched.append((programs, onsets))
    assert len(pitched) == 2 and {next(iter(p)) for p, _ in pitched} == {0, 33}
    assert drums == [(220, 38)]  # 0.5 s * 220 PPQ at 120 BPM
    assert mid.ticks_per_beat == 220


def test_invalid_notes_are_counted_not_written():
    sequence = SimpleNamespace(notes=[SimpleNamespace(pitch=200, start_time=0.0, end_time=1.0,
                                                     velocity=80, program=0, is_drum=False)])
    with pytest.raises(ValueError, match="invalid decoded note"):
        model_midi.note_sequence_to_midi_bytes(sequence)
