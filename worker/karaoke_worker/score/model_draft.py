"""Map application-owned raw MR-MT3 MIDI into canonical score tracks.

A positive note-on for an already-open channel/pitch is rejected unless it
has the identical tick and velocity. Other overlapping onsets are ambiguous
because standard MIDI cannot identify which onset a later note-off closes.
"""
from __future__ import annotations

from dataclasses import dataclass
from pathlib import Path
from types import SimpleNamespace

import pretty_midi

from ..adapters.base import StageError
from ..domain import validate_score
from . import builder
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


def _sorted_unique_notes(members):
    notes = [dict(note) for member in members for note in member.notes]
    notes.sort(key=lambda note: (note["start_ms"], note["pitch"], note["duration_ms"], note["velocity"]))
    unique_notes = []
    seen = set()
    for note in notes:
        identity = (note["pitch"], note["start_ms"], note["duration_ms"], note["velocity"])
        if identity not in seen:
            seen.add(identity)
            unique_notes.append(note)
    return unique_notes, len(notes) - len(unique_notes)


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
    deduplicated = 0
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
        notes, group_deduplicated = _sorted_unique_notes(members)
        deduplicated += group_deduplicated
        groups.append(TrackGroup(role, name, program, AUDIBLE_CHANNELS[index], "pitched", notes))

    drum_notes, drum_deduplicated = _sorted_unique_notes(drums)
    deduplicated += drum_deduplicated
    groups.append(TrackGroup("drums", "Drums", 0, 9, "drums", drum_notes))
    groups.sort(key=lambda group: group.channel)
    warnings = []
    if merged:
        warnings.append({
            "code": "instrument_tracks_merged",
            "message": "MR-MT3 instrument tracks were merged by GM family",
        })
    if deduplicated:
        warnings.append({
            "code": "notes_deduplicated",
            "message": f"{deduplicated} redundant raw MIDI duplicate note(s) were collapsed",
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
        duplicate_offsets = {}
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
                key = (message.channel, message.note)
                opening = (absolute, message.velocity)
                openings = open_notes.get(key)
                if openings and openings[0] != opening:
                    raise StageError(
                        "invalid_output",
                        "MR-MT3 raw MIDI has ambiguous overlapping notes on the same channel and pitch",
                        False,
                    )
                program_used = True
                open_notes.setdefault(key, []).append(opening)
            elif message.type == "note_off" or (message.type == "note_on" and message.velocity == 0):
                key = (message.channel, message.note)
                openings = open_notes.get(key)
                if openings:
                    start_tick, velocity = openings[0]
                    duplicate_key = (*key, start_tick, velocity)
                    previous_offset = duplicate_offsets.get(duplicate_key)
                    if previous_offset is not None and previous_offset != absolute:
                        raise StageError(
                            "invalid_output",
                            "MR-MT3 raw MIDI has ambiguous overlapping notes on the same channel and pitch",
                            False,
                        )
                    duplicate_offsets[duplicate_key] = absolute
                    openings.pop(0)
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


def build_model_score(*, seed: str, duration_ms: int, tempo_bpm: float, raw_midi, vocal_notes,
                      model_id: str, checkpoint_sha256: str) -> tuple[dict, list[dict]]:
    """Return a deterministic canonical score for one pinned model output."""
    sources, warnings = read_model_midi(raw_midi, duration_ms=duration_ms)
    groups, grouping_warnings = group_sources(sources)
    warnings.extend(grouping_warnings)
    identity = f"{seed}:{model_id}:{checkpoint_sha256}"
    tracks = []

    for group in groups:
        notes = [{
            "id": builder.note_id(identity, group.role, index),
            "pitch": item["pitch"],
            "start_ms": item["start_ms"],
            "duration_ms": item["duration_ms"],
            "velocity": item["velocity"],
        } for index, item in enumerate(group.notes)]
        if not notes:
            warnings.append({
                "code": "notes_empty",
                "message": f"No notes were detected for the {group.name} track",
            })
        tracks.append({
            "id": builder.track_id(identity, group.role),
            "name": group.name,
            "kind": group.kind,
            "channel": group.channel,
            "program": group.program,
            "volume": builder.DEFAULT_VOLUME,
            "pan": builder.DEFAULT_PAN,
            "muted": False,
            "notes": notes,
        })

    raw_vocals = sorted(vocal_notes, key=lambda item: (
        item["start_ms"], item["pitch"], item["duration_ms"], item["velocity"]))
    vocals = [{
        "id": builder.note_id(identity, "vocals", index),
        "pitch": item["pitch"],
        "start_ms": item["start_ms"],
        "duration_ms": item["duration_ms"],
        "velocity": item["velocity"],
    } for index, item in enumerate(raw_vocals)]
    if not vocals:
        warnings.append({
            "code": "notes_empty",
            "message": "No notes were detected for the Vocal melody (reference) track",
        })
    tracks.append({
        "id": builder.track_id(identity, "vocals"),
        "name": "Vocal melody (reference)",
        "kind": "pitched",
        "channel": 2,
        "program": 53,
        "volume": builder.DEFAULT_VOLUME,
        "pan": builder.DEFAULT_PAN,
        "muted": True,
        "notes": vocals,
    })

    score = {
        "schema_version": builder.SCHEMA_VERSION,
        "duration_ms": duration_ms,
        "ppq": builder.PPQ,
        "tempos": [{"time_ms": 0, "bpm": tempo_bpm}],
        "tracks": tracks,
    }
    validate_score(score)
    return score, warnings
