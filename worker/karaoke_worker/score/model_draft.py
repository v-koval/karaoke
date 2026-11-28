"""Map the application-owned raw MR-MT3 MIDI into canonical score tracks."""
from __future__ import annotations

from dataclasses import dataclass
from pathlib import Path
from types import SimpleNamespace

import pretty_midi

from ..adapters.base import StageError
from .model_midi import AUDIBLE_CHANNELS, PPQ, TEMPO

GM_FAMILIES = (
    "Piano",
    "Chromatic Percussion",
    "Organ",
    "Guitar",
    "Bass",
    "Strings",
    "Ensemble",
    "Brass",
    "Reed",
    "Pipe",
    "Synth Lead",
    "Synth Pad",
    "Synth Effects",
    "Ethnic",
    "Percussive",
    "Sound Effects",
)


@dataclass(frozen=True)
class SourceInstrument:
    channel: int
    program: int
    original_index: int
    notes: list[dict]


@dataclass(frozen=True)
class TrackGroup:
    role: str
    name: str
    program: int
    channel: int
    kind: str
    notes: list[dict]


def _sorted_notes(members):
    notes = [dict(note) for member in members for note in member.notes]
    notes.sort(key=lambda note: (note["start_ms"], note["pitch"], note["duration_ms"], note["velocity"]))
    return notes


def group_sources(sources):
    ordered = sorted(sources, key=lambda source: (source.channel, source.program, source.original_index))
    pitched = [source for source in ordered if source.channel != 9]
    drums = [source for source in ordered if source.channel == 9]
    merged = len(pitched) > 15

    if merged:
        families = {}
        for source in pitched:
            families.setdefault(source.program // 8, []).append(source)
        selected = list(families.items())
        if len(selected) > 15:
            overflow = [source for _, members in selected[14:] for source in members]
            selected = selected[:14] + [(None, overflow)]
    else:
        selected = [(None, [source]) for source in pitched]

    groups = []
    for index, (family, members) in enumerate(selected):
        if not merged:
            if len(members) != 1:
                raise ValueError("unmerged instrument groups must contain exactly one source")
            source = members[0]
            role = f"source:{source.original_index}:{source.channel}:{source.program}"
            name = pretty_midi.program_to_instrument_name(source.program)
            program = source.program
        elif family is None:
            role, name, program = "other-overflow", "Other", 0
        else:
            role = f"family:{family}"
            name = GM_FAMILIES[family]
            program = members[0].program
        groups.append(TrackGroup(role, name, program, AUDIBLE_CHANNELS[index], "pitched", _sorted_notes(members)))

    groups.append(TrackGroup("drums", "Drums", 0, 9, "drums", _sorted_notes(drums)))
    groups.sort(key=lambda group: group.channel)
    warnings = []
    if merged:
        warnings.append({
            "code": "instrument_tracks_merged",
            "message": "MR-MT3 instrument tracks were merged by GM family; no notes were removed",
        })
    return groups, warnings


def read_model_midi(path, *, duration_ms):
    import mido

    from ..adapters.basic_pitch import notes_from_midi_notes

    try:
        mid = mido.MidiFile(Path(path))
    except Exception:
        raise StageError("invalid_output", "MR-MT3 raw MIDI cannot be read", False) from None
    if mid.ticks_per_beat != PPQ or any(
            message.type == "set_tempo" and message.tempo != TEMPO
            for track in mid.tracks for message in track):
        raise StageError("invalid_output", "MR-MT3 raw MIDI has unexpected timing format", False)

    sources = []
    warnings = []
    for original_index, track in enumerate(mid.tracks):
        channel = None
        program = 0
        program_established = False
        program_used = False
        absolute = 0
        open_notes = {}
        raw_notes = []

        for message in track:
            absolute += message.time
            if hasattr(message, "channel"):
                if channel is None:
                    channel = message.channel
                elif message.channel != channel:
                    raise StageError("invalid_output", "MR-MT3 raw MIDI track has mixed channels", False)

            if message.type == "program_change":
                if (program_established or program_used) and message.program != program:
                    raise StageError("invalid_output", "MR-MT3 raw MIDI track has mixed programs", False)
                program = message.program
                program_established = True
            elif message.type == "note_on" and message.velocity > 0:
                program_used = True
                open_notes.setdefault((message.channel, message.note), []).append((absolute, message.velocity))
            elif message.type == "note_off" or (message.type == "note_on" and message.velocity == 0):
                openings = open_notes.get((message.channel, message.note))
                if openings:
                    start_tick, velocity = openings.pop(0)
                    raw_notes.append(SimpleNamespace(
                        pitch=message.note,
                        start=mido.tick2second(start_tick, PPQ, TEMPO),
                        end=mido.tick2second(absolute, PPQ, TEMPO),
                        velocity=velocity,
                    ))

        rejected = sum(len(openings) for openings in open_notes.values())
        if channel is None:
            continue
        notes, note_warnings = notes_from_midi_notes(raw_notes, duration_ms=duration_ms)
        warnings.extend(note_warnings)
        if rejected:
            warnings.append({
                "code": "notes_rejected",
                "message": f"{rejected} unterminated raw MIDI note(s) were dropped",
            })
        sources.append(SourceInstrument(channel, program, original_index, notes))

    return sources, warnings
