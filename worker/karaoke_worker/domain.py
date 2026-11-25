import math

from karaoke_worker.contracts import validate_contract

def validate_score(score: dict) -> None:
    validate_contract("score", score)
    tempos = score["tempos"]
    if any(not math.isfinite(t["bpm"]) for t in tempos):
        raise ValueError("tempo bpm must be finite")
    if tempos[0]["time_ms"] != 0:
        raise ValueError("first tempo must start at zero")
    if any(a["time_ms"] >= b["time_ms"] for a, b in zip(tempos, tempos[1:])):
        raise ValueError("tempo times must be strictly increasing")
    track_ids = set()
    note_ids = set()
    for track in score["tracks"]:
        if track["id"] in track_ids:
            raise ValueError("duplicate track id")
        track_ids.add(track["id"])
        if (track["kind"] == "drums") != (track["channel"] == 9):
            raise ValueError("drums require channel 9 and pitched tracks reject it")
        for note in track["notes"]:
            if note["id"] in note_ids:
                raise ValueError("duplicate note id")
            note_ids.add(note["id"])
            if note["start_ms"] + note["duration_ms"] > score["duration_ms"]:
                raise ValueError("note outside duration")

def validate_lyrics(lyrics: dict) -> None:
    validate_contract("lyrics", lyrics)
    previous_end = 0
    line_ids = set()
    for line in lyrics["lines"]:
        if line["id"] in line_ids:
            raise ValueError("duplicate line id")
        line_ids.add(line["id"])
        if line["start_ms"] >= line["end_ms"] or line["end_ms"] > lyrics["duration_ms"]:
            raise ValueError("invalid line timing")
        if line["start_ms"] < previous_end:
            raise ValueError("overlapping lines")
        if not math.isfinite(line["confidence"]):
            raise ValueError("line confidence must be finite")
        previous_end = line["end_ms"]
        previous_word_end = line["start_ms"]
        for word in line["words"]:
            if not math.isfinite(word["confidence"]):
                raise ValueError("word confidence must be finite")
            if word["start_ms"] >= word["end_ms"]:
                raise ValueError("invalid word timing")
            if word["start_ms"] < line["start_ms"] or word["end_ms"] > line["end_ms"]:
                raise ValueError("word outside line")
            if word["start_ms"] < previous_word_end:
                raise ValueError("overlapping words")
            previous_word_end = word["end_ms"]
