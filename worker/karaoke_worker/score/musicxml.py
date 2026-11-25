"""MusicXML (partwise 4.0) export of a canonical score through music21.

The canonical JSON score is the source of truth; notation is a derived export
that keeps its timing. :func:`score_to_musicxml_bytes` validates the score with
the domain rules, then builds a music21 ``Score``:

* one ``Part`` per *unmuted* track (muted tracks never sound in exports),
  named after the track, with GM instrument metadata from its program and
  channel. Drum tracks hold ``Unpitched`` notes whose display pitch is the
  stored MIDI pitch (36 displays as C2) and a percussion clef;
* positions are the exact quarter-note positions of the canonical
  milliseconds on the canonical tempo map
  (:func:`~karaoke_worker.score.timing.ms_to_quarters`), with no musical grid:
  each note start and end is only rounded to the MusicXML resolution of
  1/:data:`DIVISIONS` quarter (at most 0.08 ms at 20 bpm), so a parsed note
  maps back to its canonical start and duration within 1 ms;
* measures (4/4) and voices are built explicitly: overlapping notes go to
  separate voices, gaps are rests, and notes crossing a barline are split
  into tied pieces. A length music21 cannot name (e.g. 389 ms at 97.531 bpm)
  is written as a quarter note with a tuplet ratio of exactly that length;
* every canonical tempo is a ``MetronomeMark`` in the first part at its exact
  position;
* a score with no sounding track exports one silent part.

Output is byte-deterministic: the encoding date is removed and music21's
random part/instrument ids are renumbered in document order.
"""

from __future__ import annotations

import math
import re
from fractions import Fraction
from typing import Any, Mapping

from music21 import clef, duration, instrument, metadata, meter, note, pitch, stream, tempo, tie
from music21.musicxml.m21ToXml import GeneralObjectExporter

from ..domain import validate_score
from .timing import ms_to_quarters, tempos_from_score

DIVISIONS = 10080  # music21's MusicXML divisions per quarter note
MEASURE = Fraction(4)  # 4/4
TITLE = "Karaoke score"

# Note types music21 can write to MusicXML (2048th is refused as too short).
_NAMED = frozenset({"breve", "whole", "half", "quarter", "eighth", "16th", "32nd", "64th", "128th", "256th", "512th", "1024th"})
_ID = re.compile(rb'id="([PI])[0-9a-f]{32}"')
_DATE = re.compile(rb"\s*<encoding-date>[^<]*</encoding-date>")


def _position(ms: int, tempos) -> Fraction:
    """Exact quarter position, rounded half up to 1/DIVISIONS quarter."""
    exact = ms_to_quarters(ms, tempos) * DIVISIONS
    return Fraction(math.floor(exact + Fraction(1, 2)), DIVISIONS)


def _duration(length: Fraction) -> duration.Duration:
    """A duration of exactly ``length`` quarters that MusicXML can name."""
    d = duration.Duration(length)
    if d.type in _NAMED and all(t.durationActual.type in _NAMED for t in d.tuplets) and d.quarterLength == length:
        return d
    d = duration.Duration("quarter")
    d.appendTuplet(duration.Tuplet(numberNotesActual=length.denominator, numberNotesNormal=length.numerator,
                                   durationActual="quarter", durationNormal="quarter"))
    assert d.quarterLength == length
    return d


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


def _sounding(track: Mapping[str, Any], midi: int) -> note.NotRest:
    if track["kind"] == "drums":
        shown = pitch.Pitch(midi=midi)
        n = note.Unpitched()
        n.displayStep, n.displayOctave = shown.step, shown.octave
        return n
    return note.Note(midi=midi)


def _voices(spans: list[tuple[Fraction, Fraction, int]]) -> list[list[tuple[Fraction, Fraction, int]]]:
    """Greedy, deterministic assignment of (start, end, pitch) spans to non-overlapping voices."""
    voices: list[list[tuple[Fraction, Fraction, int]]] = []
    for span in sorted(spans):
        for voice in voices:
            if voice[-1][1] <= span[0]:
                voice.append(span)
                break
        else:
            voices.append([span])
    return voices or [[]]


def _measure_voice(track, voice, m_start: Fraction, number: int) -> stream.Voice:
    v = stream.Voice(id=str(number))
    m_end = m_start + MEASURE
    cursor = m_start
    for start, end, midi in voice:
        piece_start, piece_end = max(start, m_start), min(end, m_end)
        if piece_start >= piece_end:
            continue
        if piece_start > cursor:
            v.append(note.Rest(duration=_duration(piece_start - cursor)))
        n = _sounding(track, midi)
        n.duration = _duration(piece_end - piece_start)
        if start < m_start or end > m_end:
            n.tie = tie.Tie("continue" if start < m_start and end > m_end else "stop" if start < m_start else "start")
        v.append(n)
        cursor = piece_end
    if cursor < m_end:
        v.append(note.Rest(duration=_duration(m_end - cursor)))
    return v


def score_to_musicxml_bytes(score: Mapping[str, Any]) -> bytes:
    validate_score(dict(score))
    tempos = tempos_from_score(score)
    tracks = [t for t in score["tracks"] if not t["muted"]]
    layouts = []
    end = _position(score["duration_ms"], tempos)
    for track in tracks:
        spans = []
        for n in track["notes"]:
            start = _position(n["start_ms"], tempos)
            stop = max(_position(n["start_ms"] + n["duration_ms"], tempos), start + Fraction(1, DIVISIONS))
            spans.append((start, stop, n["pitch"]))
            end = max(end, stop)
        layouts.append((track, _voices(spans)))
    if not layouts:
        layouts.append(({"name": "Silence", "kind": "pitched", "program": 0, "channel": 0}, [[]]))
    measures = max(1, math.ceil(end / MEASURE))
    marks = [(_position(t.time_ms, tempos), t.bpm) for t in tempos]

    out = stream.Score()
    out.metadata = metadata.Metadata(title=TITLE)
    for index, (track, voices) in enumerate(layouts):
        part = stream.Part()
        part.partName = track["name"]
        for m in range(measures):
            m_start = MEASURE * m
            measure = stream.Measure(number=m + 1)
            if m == 0:
                if tracks:
                    measure.insert(0, _instrument(track))
                measure.insert(0, clef.PercussionClef() if track["kind"] == "drums" else clef.TrebleClef())
                measure.insert(0, meter.TimeSignature("4/4"))
            if index == 0:
                for position, bpm in marks:
                    if m_start <= position < m_start + MEASURE:
                        measure.insert(position - m_start, tempo.MetronomeMark(number=bpm, referent="quarter"))
            for number, voice in enumerate(voices, start=1):
                measure.insert(0, _measure_voice(track, voice, m_start, number))
            part.append(measure)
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
