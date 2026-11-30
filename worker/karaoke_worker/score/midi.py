"""Standard MIDI export (and a reader for round-trip checks) of a canonical score.

The canonical JSON score is the source of truth; MIDI is a derived export.
:func:`score_to_midi_bytes` validates the score with the domain rules first,
then writes a type-1 file at PPQ 480 (text meta events in UTF-8):

* track 0 is the tempo map: a 4/4 time signature and one ``set_tempo`` per
  canonical tempo at its :func:`~karaoke_worker.score.timing.tempo_ticks`
  position;
* one track per *unmuted* canonical track: ``track_name``, ``program_change``,
  volume (CC 7) and pan (CC 10) at tick 0, then its notes on the track's
  channel (drum tracks are channel 9 by contract). Muted tracks stay in the
  canonical JSON but never sound in an export. Unmuted tracks must have
  distinct channels;
* same-pitch notes must not overlap after conversion to actual MIDI ticks.
  Such overlaps are rejected because note-offs cannot be paired with their
  onsets unambiguously; notes merely touching at an end/onset remain valid;
* events are ordered by ``(tick, priority, pitch)`` with note-off priority 0
  and note-on priority 1, so a note ending where the next begins is released
  first; a note is at least one tick long so it can never vanish;
* every track ends with exactly one ``end_of_track`` at the score end (or
  its last event, if later).

The output is a pure function of the score: equal scores give equal bytes.
"""

from __future__ import annotations

import io
import math
import uuid
from fractions import Fraction
from typing import Any, Mapping

import mido

from ..domain import validate_score
from .timing import Tempo, ms_to_tick, tempo_ticks, tempos_from_score, tick_to_ms

PPQ = 480
CHARSET = "utf-8"
DRUM_CHANNEL = 9
DEFAULT_VOLUME = 100
DEFAULT_PAN = 64
MIDI_NAMESPACE = uuid.UUID("0b8f7c3e-2f4a-5d61-9a7e-4c2d8b1f6e93")

_HEADER, _NOTE_OFF, _NOTE_ON = -1, 0, 1


def _microseconds_per_beat(bpm: float) -> int:
    return math.floor(Fraction(60_000_000) / Fraction(bpm) + Fraction(1, 2))


def _to_track(events: list[tuple], end_tick: int) -> mido.MidiTrack:
    track = mido.MidiTrack()
    now = 0
    for tick, _priority, _order, msg in sorted(events, key=lambda e: e[:3]):
        track.append(msg.copy(time=tick - now))
        now = tick
    track.append(mido.MetaMessage("end_of_track", time=max(end_tick, now) - now))
    return track


def _note_ticks(note: Mapping[str, Any], tempos: list[Tempo]) -> tuple[int, int]:
    start = ms_to_tick(note["start_ms"], tempos, PPQ)
    end = ms_to_tick(note["start_ms"] + note["duration_ms"], tempos, PPQ)
    return start, max(end, start + 1)


def score_to_midi_bytes(score: Mapping[str, Any]) -> bytes:
    validate_score(dict(score))
    tempos = tempos_from_score(score)
    end_tick = ms_to_tick(score["duration_ms"], tempos, PPQ)

    channels = set()
    prepared_tracks = []
    for track in score["tracks"]:
        if track["muted"]:
            continue
        ch = int(track["channel"])
        if ch in channels:
            raise ValueError("Unmuted tracks with duplicate MIDI channels cannot be exported safely")
        channels.add(ch)
        timed_notes = [(item, *_note_ticks(item, tempos)) for item in track["notes"]]
        pitches = {}
        for item, start, end in timed_notes:
            pitches.setdefault(item["pitch"], []).append((start, end))
        for intervals in pitches.values():
            previous_end = -1
            for start, end in sorted(intervals):
                if start < previous_end:
                    raise ValueError("Same-pitch overlapping notes cannot be exported unambiguously to MIDI")
                previous_end = max(previous_end, end)
        prepared_tracks.append((track, timed_notes))

    mid = mido.MidiFile(type=1, ticks_per_beat=PPQ, charset=CHARSET)
    tempo_events: list[tuple] = [(0, _HEADER, 0, mido.MetaMessage("track_name", name="Tempo")),
                                 (0, _HEADER, 1, mido.MetaMessage("time_signature", numerator=4, denominator=4))]
    for tick, tempo in zip(tempo_ticks(tempos, PPQ), tempos):
        tempo_events.append((tick, _HEADER, 2, mido.MetaMessage("set_tempo", tempo=_microseconds_per_beat(tempo.bpm))))
    mid.tracks.append(_to_track(tempo_events, end_tick))

    for track, timed_notes in prepared_tracks:
        # Integral JSON floats are valid contract integers, but mido requires
        # Python ints for channel/program/controller/pitch/velocity bytes.
        ch = int(track["channel"])
        events: list[tuple] = [
            (0, _HEADER, -3, mido.MetaMessage("track_name", name=track["name"])),
            (0, _HEADER, -2, mido.Message("program_change", channel=ch, program=int(track["program"]))),
            (0, _HEADER, -1, mido.Message("control_change", channel=ch, control=7, value=int(track["volume"]))),
            (0, _HEADER, 0, mido.Message("control_change", channel=ch, control=10, value=int(track["pan"]))),
        ]
        for item, start, end in timed_notes:
            pitch = int(item["pitch"])
            events.append((start, _NOTE_ON, pitch, mido.Message("note_on", channel=ch, note=pitch, velocity=int(item["velocity"]))))
            events.append((end, _NOTE_OFF, pitch, mido.Message("note_off", channel=ch, note=pitch, velocity=0)))
        mid.tracks.append(_to_track(events, end_tick))

    buf = io.BytesIO()
    mid.save(file=buf)
    return buf.getvalue()


# ---- reading (round-trip checks and imports) ----


def _absolute(track: mido.MidiTrack):
    tick = 0
    for msg in track:
        tick += msg.time
        yield tick, msg


def _read_tempos(mid: mido.MidiFile) -> list[Tempo]:
    changes = sorted((tick, msg.tempo) for track in mid.tracks for tick, msg in _absolute(track) if msg.type == "set_tempo")
    tempos = [Tempo(0, 120.0)]
    for tick, micros in changes:
        bpm = round(60_000_000 / micros, 3)
        time_ms = tick_to_ms(tick, tempos, mid.ticks_per_beat)
        if time_ms == tempos[-1].time_ms:
            tempos[-1] = Tempo(time_ms, bpm)
        else:
            tempos.append(Tempo(time_ms, bpm))
    return tempos


def midi_bytes_to_score(data: bytes, *, duration_ms: int, seed: str = "") -> dict:
    """Read a MIDI file into a validated canonical score of ``duration_ms``.

    Notes starting at or after the end are dropped and notes running past it
    are shortened; ids are UUIDv5 of ``seed`` and the track/note index.
    A positive note-on for an already-open channel/pitch is rejected rather
    than pairing the overlapping onsets and note-offs ambiguously.
    """
    mid = mido.MidiFile(file=io.BytesIO(data), charset=CHARSET)
    ppq = mid.ticks_per_beat
    tempos = _read_tempos(mid)
    tracks = []
    for t_index, track in enumerate(mid.tracks):
        name, channel, program, volume, pan = None, None, 0, DEFAULT_VOLUME, DEFAULT_PAN
        open_notes: dict[tuple[int, int], list[tuple[int, int]]] = {}
        notes = []
        for tick, msg in _absolute(track):
            if msg.type == "track_name" and name is None:
                name = msg.name
            if not hasattr(msg, "channel"):
                continue
            channel = msg.channel if channel is None else channel
            if msg.type == "program_change":
                program = msg.program
            elif msg.type == "control_change" and msg.control == 7:
                volume = msg.value
            elif msg.type == "control_change" and msg.control == 10:
                pan = msg.value
            elif msg.type == "note_on" and msg.velocity > 0:
                key = (msg.channel, msg.note)
                if open_notes.get(key):
                    raise ValueError("Same-pitch overlapping notes cannot be imported unambiguously from MIDI")
                open_notes.setdefault(key, []).append((tick, msg.velocity))
            elif msg.type in ("note_on", "note_off") and open_notes.get((msg.channel, msg.note)):
                start_tick, velocity = open_notes[(msg.channel, msg.note)].pop(0)
                start = tick_to_ms(start_tick, tempos, ppq)
                end = min(tick_to_ms(tick, tempos, ppq), duration_ms)
                if start < duration_ms:
                    notes.append((msg.note, start, max(1, end - start) if start + 1 <= duration_ms else 0, velocity))
        if channel is None:
            continue
        notes = sorted(n for n in notes if n[2] >= 1)
        tracks.append({
            "id": str(uuid.uuid5(MIDI_NAMESPACE, f"{seed}:track:{t_index}")),
            "name": name or f"Track {len(tracks) + 1}",
            "kind": "drums" if channel == DRUM_CHANNEL else "pitched",
            "channel": channel, "program": program, "volume": volume, "pan": pan, "muted": False,
            "notes": [{"id": str(uuid.uuid5(MIDI_NAMESPACE, f"{seed}:note:{t_index}:{i}")), "pitch": p, "start_ms": s,
                       "duration_ms": d, "velocity": v} for i, (p, s, d, v) in enumerate(notes)],
        })
    score = {"schema_version": 1, "duration_ms": duration_ms, "ppq": 480,
             "tempos": [{"time_ms": t.time_ms, "bpm": t.bpm} for t in tempos], "tracks": tracks}
    validate_score(score)
    return score
