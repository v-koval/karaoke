"""MusicXML (partwise 4.0) export of a canonical score through music21.

The canonical JSON score is the source of truth; notation is a derived,
human-readable export. :func:`score_to_musicxml_bytes` validates the score
with the domain rules, then builds a music21 ``Score``:

* one ``Part`` per *unmuted* track (muted tracks never sound in exports),
  named after the track, with GM instrument metadata from its program and
  channel. Drum tracks hold ``Unpitched`` notes whose display pitch is the
  stored MIDI pitch (36 displays as C2);
* offsets and lengths come from the same tempo map as MIDI
  (:func:`~karaoke_worker.score.timing.ms_to_tick` at PPQ 480), quantized to a
  32nd-note grid (60 ticks) so every duration is expressible; a note is at
  least one grid step. Overlapping notes become voices;
* every canonical tempo is a ``MetronomeMark`` in the first part, 4/4 time;
* a score with no sounding track exports one silent part.

Output is made byte-deterministic: the encoding date is removed and
music21's random part/instrument ids are renumbered in document order.
"""

from __future__ import annotations

import re
from fractions import Fraction
from typing import Any, Mapping

from music21 import clef, instrument, metadata, meter, note, pitch, stream, tempo
from music21.musicxml.m21ToXml import GeneralObjectExporter

from ..domain import validate_score
from .timing import ms_to_tick, tempo_ticks, tempos_from_score

PPQ = 480
GRID = PPQ // 8  # 32nd note
TITLE = "Karaoke score"

_ID = re.compile(rb'id="([PI])[0-9a-f]{32}"')
_DATE = re.compile(rb"\s*<encoding-date>[^<]*</encoding-date>")


def _grid(tick: int) -> int:
    return ((tick + GRID // 2) // GRID) * GRID


def _ql(ticks: int) -> Fraction:
    return Fraction(ticks, PPQ)


def _instrument(track: Mapping[str, Any]) -> instrument.Instrument:
    if track["kind"] == "drums":
        inst = instrument.UnpitchedPercussion()
    else:
        try:
            inst = instrument.instrumentFromMidiProgram(track["program"])
        except Exception:  # music21 lacks a class for a few programs
            inst = instrument.Instrument()
    inst.midiProgram = track["program"]
    inst.midiChannel = track["channel"]
    inst.partName = track["name"]
    return inst


def _note(track: Mapping[str, Any], midi: int, length: int) -> note.NotRest:
    if track["kind"] == "drums":
        shown = pitch.Pitch(midi=midi)
        n = note.Unpitched(quarterLength=_ql(length))
        n.displayStep, n.displayOctave = shown.step, shown.octave
    else:
        n = note.Note(midi=midi, quarterLength=_ql(length))
    return n


def score_to_musicxml_bytes(score: Mapping[str, Any]) -> bytes:
    validate_score(dict(score))
    tempos = tempos_from_score(score)
    out = stream.Score()
    out.metadata = metadata.Metadata(title=TITLE)
    parts = []
    for track in score["tracks"]:
        if track["muted"]:
            continue
        part = stream.Part()
        part.partName = track["name"]
        part.insert(0, _instrument(track))
        part.insert(0, meter.TimeSignature("4/4"))
        if track["kind"] == "drums":
            part.insert(0, clef.PercussionClef())
        for n in sorted(track["notes"], key=lambda n: (n["start_ms"], n["pitch"], n["duration_ms"])):
            start = _grid(ms_to_tick(n["start_ms"], tempos, PPQ))
            end = max(_grid(ms_to_tick(n["start_ms"] + n["duration_ms"], tempos, PPQ)), start + GRID)
            part.insert(_ql(start), _note(track, n["pitch"], end - start))
        parts.append(part)
    if not parts:
        part = stream.Part()
        part.partName = "Silence"
        part.insert(0, meter.TimeSignature("4/4"))
        end = _grid(ms_to_tick(score["duration_ms"], tempos, PPQ))
        part.insert(0, note.Rest(quarterLength=_ql(max(end, GRID))))
        parts.append(part)
    for tick, t in zip(tempo_ticks(tempos, PPQ), tempos):
        parts[0].insert(_ql(_grid(tick)), tempo.MetronomeMark(number=t.bpm, referent="quarter"))
    for part in parts:
        out.insert(0, part)

    data = GeneralObjectExporter(out).parse()
    data = _DATE.sub(b"", data)
    ids: dict[bytes, bytes] = {}
    counters = {b"P": 0, b"I": 0}

    def renumber(match: re.Match) -> bytes:
        key = match.group(0)
        if key not in ids:
            counters[match.group(1)] += 1
            ids[key] = b'id="' + match.group(1) + str(counters[match.group(1)]).encode() + b'"'
        return ids[key]

    return _ID.sub(renumber, data)
