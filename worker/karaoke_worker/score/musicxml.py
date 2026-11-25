"""MusicXML (partwise 4.0) export of a canonical score through music21.

The canonical JSON score is the source of truth; notation is a derived export
that keeps its timing. :func:`score_to_musicxml_bytes` validates the score with
the domain rules, then builds a music21 ``Score``:

* one ``Part`` per *unmuted* track (muted tracks never sound in exports),
  named after the track, with GM instrument metadata from its program and
  channel. Drum tracks hold ``Unpitched`` notes whose display pitch is the
  stored MIDI pitch (36 displays as C2) and a percussion clef; each drum note
  also references a per-pitch instrument whose ``midi-unpitched`` is the MIDI
  pitch + 1, so its sound (e.g. 42, which displays like 41) is kept
  (:func:`_map_drums`);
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
import xml.etree.ElementTree as ET
from fractions import Fraction
from typing import Any, Mapping

from music21 import clef, duration, instrument, metadata, meter, note, pitch, stream, tempo, tie
from music21.exceptions21 import Music21Exception
from music21.midi.percussion import PercussionMapper
from music21.musicxml.m21ToXml import GeneralObjectExporter

from ..adapters.base import StageError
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
    """A duration of exactly ``length`` quarters that music21 can always export.

    A plain named value (optionally single-dotted, no tuplet) is used as is.
    Anything else is one quarter note with the explicit exact tuplet ratio
    ``denominator:numerator``. music21's own choice for such lengths (nested
    or 2048th-based tuplets, complex durations) cannot be written to MusicXML,
    so it is never used.
    """
    if not isinstance(length, Fraction) or length <= 0:
        raise ValueError("MusicXML durations must be positive Fractions of a quarter note")
    d = duration.Duration(length)
    if d.type in _NAMED and not d.tuplets and d.dots <= 1 and Fraction(d.quarterLength) == length:
        return d
    d = duration.Duration("quarter")
    d.appendTuplet(duration.Tuplet(numberNotesActual=length.denominator, numberNotesNormal=length.numerator,
                                   durationActual="quarter", durationNormal="quarter"))
    if Fraction(d.quarterLength) != length:
        raise ValueError(f"cannot represent a duration of {length} quarters exactly")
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


def _measure_voice(track, voice, m_start: Fraction, number: int, sounds: list[int]) -> stream.Voice:
    """One measure of one voice; appends the MIDI pitch of every written note piece to ``sounds``."""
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
        sounds.append(midi)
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
    drum_sounds: dict[int, dict[tuple[str, str], list[int]]] = {}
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
                sounds: list[int] = []
                measure.insert(0, _measure_voice(track, voice, m_start, number, sounds))
                if track["kind"] == "drums":
                    drum_sounds.setdefault(index, {})[(str(m + 1), str(number))] = sounds
            part.append(measure)
        out.insert(0, part)

    try:
        data = GeneralObjectExporter(out).parse()
    except Music21Exception:
        # Safety net: music21's messages may carry internals; report a fixed one.
        raise StageError("invalid_output", "The score could not be exported as MusicXML", False) from None
    data = _DATE.sub(b"", data)
    ids: dict[bytes, bytes] = {}
    counters = {b"P": 0, b"I": 0}

    def renumber(match: re.Match) -> bytes:
        key = match.group(0)
        if key not in ids:
            counters[match.group(1)] += 1
            ids[key] = b'id="' + match.group(1) + str(counters[match.group(1)]).encode() + b'"'
        return ids[key]

    data = _ID.sub(renumber, data)
    if not drum_sounds:
        return data
    try:
        return _map_drums(data, drum_sounds)
    except (ValueError, ET.ParseError):
        raise StageError("invalid_output", "The MusicXML drum instruments could not be mapped", False) from None


def _drum_name(midi: int) -> str:
    try:
        return PercussionMapper().midiPitchToInstrument(midi).instrumentName or f"Percussion {midi}"
    except Exception:  # pitches without a GM percussion name
        return f"Percussion {midi}"


def _map_drums(data: bytes, drum_sounds: dict[int, dict[tuple[str, str], list[int]]]) -> bytes:
    """Give every drum note its MIDI sound: one score-instrument + midi-instrument
    (channel 10, ``midi-unpitched`` = MIDI pitch + 1, MusicXML counts 1..128)
    per distinct pitch of a drum part, and an ``<instrument id>`` on each note.
    music21 writes neither, so the exported XML is rewritten here; staff
    display and timing are untouched."""
    doctype = re.search(rb"<!DOCTYPE[^>]*>", data)
    root = ET.fromstring(data)
    part_ids = [sp.get("id") for sp in root.iter("score-part")]
    parts = {p.get("id"): p for p in root.findall("part")}
    for index, sounds in drum_sounds.items():
        part_id = part_ids[index]
        score_part = next(sp for sp in root.iter("score-part") if sp.get("id") == part_id)
        pitches = sorted({m for seq in sounds.values() for m in seq})
        ids = {m: f"{part_id}-I{m + 1}" for m in pitches}
        children = list(score_part)
        old = [c for c in children if c.tag in ("score-instrument", "midi-instrument")]
        at = children.index(old[0]) if old else len(children)
        for c in old:
            score_part.remove(c)
        for offset, m in enumerate(pitches):
            si = ET.Element("score-instrument", id=ids[m])
            ET.SubElement(si, "instrument-name").text = _drum_name(m)
            score_part.insert(at + offset, si)
        for m in pitches:
            mi = ET.SubElement(score_part, "midi-instrument", id=ids[m])
            ET.SubElement(mi, "midi-channel").text = "10"
            ET.SubElement(mi, "midi-unpitched").text = str(m + 1)
        remaining = {key: list(seq) for key, seq in sounds.items()}
        for measure in parts[part_id].findall("measure"):
            for n in measure.findall("note"):
                if n.find("rest") is not None:
                    continue
                queue = remaining.get((measure.get("number"), n.findtext("voice") or "1"))  # single voices are unnumbered
                if not queue:
                    raise ValueError("MusicXML drum notes do not match the exported score")
                for old_ref in n.findall("instrument"):
                    n.remove(old_ref)
                kids = list(n)
                pos = kids.index(n.find("duration")) + 1
                while pos < len(kids) and kids[pos].tag == "tie":
                    pos += 1
                n.insert(pos, ET.Element("instrument", id=ids[queue.pop(0)]))
        if any(remaining.values()):
            raise ValueError("MusicXML drum notes do not match the exported score")
    ET.indent(root, space="  ")
    head = b'<?xml version="1.0" encoding="utf-8"?>\n' + (doctype.group(0) + b"\n" if doctype else b"")
    return head + ET.tostring(root, encoding="utf-8", xml_declaration=False) + b"\n"
