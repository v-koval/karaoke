"""Application-owned boundary between mt3-infer internals and raw MIDI."""
from __future__ import annotations

import io
import math
from collections import defaultdict

import mido

PPQ = 220
TEMPO = 500000
AUDIBLE_CHANNELS = tuple(list(range(9)) + list(range(10, 16)))


def decode_note_sequence(outputs, codec, decode_fn):
    predictions = []
    for tokens, frame_times in zip(outputs["tokens"], outputs["frame_times"], strict=True):
        valid = tokens[tokens >= 0]
        if len(valid):
            predictions.append({"est_tokens": valid, "start_time": float(frame_times[0])})
    return decode_fn(predictions, codec)


def _events_to_track(events, end_tick):
    track = mido.MidiTrack()
    now = 0
    for tick, priority, pitch, message in sorted(events, key=lambda event: event[:3]):
        track.append(message.copy(time=tick - now))
        now = tick
    track.append(mido.MetaMessage("end_of_track", time=max(0, end_tick - now)))
    return track


def note_sequence_to_midi_bytes(sequence):
    groups = defaultdict(list)
    for note in sequence.notes:
        values = (note.pitch, note.start_time, note.end_time, note.velocity, note.program)
        if (not isinstance(note.pitch, int) or isinstance(note.pitch, bool) or not 0 <= note.pitch <= 127
                or not all(math.isfinite(float(v)) for v in values[1:4])
                or note.start_time < 0 or note.end_time < note.start_time
                or not isinstance(note.program, int) or isinstance(note.program, bool) or not 0 <= note.program <= 127):
            raise ValueError("invalid decoded note")
        groups[(bool(note.is_drum), note.program)].append(note)
    mid = mido.MidiFile(type=1, ticks_per_beat=PPQ)
    header = mido.MidiTrack()
    header.append(mido.MetaMessage("set_tempo", tempo=TEMPO, time=0))
    header.append(mido.MetaMessage("end_of_track", time=0))
    mid.tracks.append(header)
    pitched_index = 0
    for is_drum, program in sorted(groups, key=lambda item: (item[0], item[1])):
        # Diagnostic tracks may reuse channels; later mapping canonically collapses GM families.
        channel = 9 if is_drum else AUDIBLE_CHANNELS[pitched_index % len(AUDIBLE_CHANNELS)]
        pitched_index += not is_drum
        name = "Drums" if is_drum else f"GM {program}"
        events = [(0, -2, 0, mido.MetaMessage("track_name", name=name)),
                  (0, -1, 0, mido.Message("program_change", channel=channel, program=program))]
        end_tick = 0
        for note in groups[(is_drum, program)]:
            start = round(note.start_time * 2 * PPQ)
            end = max(start + 1, round(note.end_time * 2 * PPQ))
            velocity = min(127, max(1, int(note.velocity)))
            events.append((start, 1, note.pitch, mido.Message("note_on", channel=channel,
                                                               note=note.pitch, velocity=velocity)))
            events.append((end, 0, note.pitch, mido.Message("note_off", channel=channel,
                                                             note=note.pitch, velocity=0)))
            end_tick = max(end_tick, end)
        mid.tracks.append(_events_to_track(events, end_tick))
    output = io.BytesIO()
    mid.save(file=output)
    return output.getvalue()
