"""Contract validation: JSON Schema, then semantic invariants.

Every failure is a ``ContractError`` (a ``ValueError``) carrying the canonical
field path used by the Go API too (``$`` root, ``.key``, ``[i]``), e.g.
``$.tracks[0].notes[0].start_ms``. internal/contracts implements the same
checks in the same order; contracts/testdata/validation_errors.json pins both.
"""
import math

from karaoke_worker.contracts import ContractError, validate_contract
from karaoke_worker.score.timing import ms_to_tick, tempos_from_score

MIDI_PPQ = 480
DUPLICATE_CHANNEL_MESSAGE = "Unmuted tracks with duplicate MIDI channels cannot be exported safely"
OVERLAPPING_NOTES_MESSAGE = "Same-pitch overlapping notes cannot be exported unambiguously to MIDI"


def validate_score(score: dict) -> None:
    validate_contract("score", score)

    def fail(path: str, message: str):
        raise ContractError("score", path, message)

    tempos = score["tempos"]
    for i, tempo in enumerate(tempos):
        if not math.isfinite(tempo["bpm"]):
            fail(f"$.tempos[{i}].bpm", "tempo bpm must be finite")
    if tempos[0]["time_ms"] != 0:
        fail("$.tempos[0].time_ms", "first tempo must start at zero")
    for i in range(1, len(tempos)):
        if tempos[i - 1]["time_ms"] >= tempos[i]["time_ms"]:
            fail(f"$.tempos[{i}].time_ms", "tempo times must be strictly increasing")
    track_ids = set()
    note_ids = set()
    channels = set()
    tempo_map = tempos_from_score(score)
    for t, track in enumerate(score["tracks"]):
        at = f"$.tracks[{t}]"
        if track["id"] in track_ids:
            fail(f"{at}.id", "duplicate track id")
        track_ids.add(track["id"])
        if (track["kind"] == "drums") != (track["channel"] == 9):
            fail(f"{at}.channel", "drums require channel 9 and pitched tracks reject it")
        if not track["muted"]:
            if track["channel"] in channels:
                fail(f"{at}.channel", DUPLICATE_CHANNEL_MESSAGE)
            channels.add(track["channel"])
        for n, note in enumerate(track["notes"]):
            nat = f"{at}.notes[{n}]"
            if note["id"] in note_ids:
                fail(f"{nat}.id", "duplicate note id")
            note_ids.add(note["id"])
            if note["start_ms"] + note["duration_ms"] > score["duration_ms"]:
                field = "start_ms" if note["start_ms"] >= score["duration_ms"] else "duration_ms"
                fail(f"{nat}.{field}", "note outside duration")
        if track["muted"]:
            continue
        pitches = {}
        for n, note in enumerate(track["notes"]):
            start = ms_to_tick(note["start_ms"], tempo_map, MIDI_PPQ)
            end = max(ms_to_tick(note["start_ms"] + note["duration_ms"], tempo_map, MIDI_PPQ), start + 1)
            pitches.setdefault(note["pitch"], []).append((start, end, n))
        for intervals in pitches.values():
            previous_end = -1
            for start, end, n in sorted(intervals):
                if start < previous_end:
                    fail(f"{at}.notes[{n}].start_ms", OVERLAPPING_NOTES_MESSAGE)
                previous_end = max(previous_end, end)


def validate_lyrics(lyrics: dict) -> None:
    validate_contract("lyrics", lyrics)

    def fail(path: str, message: str):
        raise ContractError("lyrics", path, message)

    previous_end = 0
    line_ids = set()
    for l, line in enumerate(lyrics["lines"]):
        at = f"$.lines[{l}]"
        if line["id"] in line_ids:
            fail(f"{at}.id", "duplicate line id")
        line_ids.add(line["id"])
        if line["start_ms"] >= line["end_ms"] or line["end_ms"] > lyrics["duration_ms"]:
            fail(f"{at}.end_ms", "invalid line timing")
        if line["start_ms"] < previous_end:
            fail(f"{at}.start_ms", "overlapping lines")
        if not math.isfinite(line["confidence"]):
            fail(f"{at}.confidence", "line confidence must be finite")
        previous_end = line["end_ms"]
        previous_word_end = line["start_ms"]
        for w, word in enumerate(line["words"]):
            wat = f"{at}.words[{w}]"
            if not math.isfinite(word["confidence"]):
                fail(f"{wat}.confidence", "word confidence must be finite")
            if word["start_ms"] >= word["end_ms"]:
                fail(f"{wat}.end_ms", "invalid word timing")
            if word["start_ms"] < line["start_ms"]:
                fail(f"{wat}.start_ms", "word outside line")
            if word["end_ms"] > line["end_ms"]:
                fail(f"{wat}.end_ms", "word outside line")
            if word["start_ms"] < previous_word_end:
                fail(f"{wat}.start_ms", "overlapping words")
            previous_word_end = word["end_ms"]


def validate_visualizer(visualizer: dict) -> None:
    validate_contract("visualizer", visualizer)
