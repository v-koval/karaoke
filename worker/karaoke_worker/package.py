"""Rendering helpers for previews and karaoke packages.

* :func:`clip_score` cuts a preview range out of a canonical score into a
  temporary score: notes intersecting ``[start_ms, end_ms)`` are clipped to it
  and shifted so the range starts at 0 ms; the tempo map is rebased (the tempo
  active at ``start_ms`` becomes the tempo at 0 ms and later changes inside the
  range keep their offsets). The saved revision is never modified.
* :func:`audible_note_count` counts the notes that can sound in an export
  (unmuted tracks with a non-zero volume).
* :func:`lyrics_to_vtt` writes WebVTT cues (``HH:MM:SS.mmm``), one per lyric
  line with the line UUID as cue identifier; cue text is escaped (``&``,
  ``<``, ``>``) and newlines become spaces, so no markup or cue timing can be
  injected through lyrics.
* :func:`render_accompaniment` renders the score with FluidSynth and
  normalizes the result to 44.1 kHz stereo 16-bit PCM of exactly
  ``round(duration_ms * 44.1)`` sample frames (padded with silence or
  trimmed), the reference for every published medium.
"""

from __future__ import annotations

import copy
import threading
from pathlib import Path
from typing import Any, Mapping

from .adapters import ffmpeg, fluidsynth
from .adapters.base import StageError, run_bounded
from .contracts import contract_json_dumps
from .domain import validate_score
from .score.midi import score_to_midi_bytes

SAMPLE_RATE = 44100
MAX_PREVIEW_MS = 30_000


def _invalid(message: str) -> StageError:
    return StageError("invalid_input", message, False)


def clip_score(score: Mapping[str, Any], start_ms: int, end_ms: int) -> dict:
    """A validated temporary score of the range ``[start_ms, end_ms)`` shifted to 0 ms."""
    duration = score["duration_ms"]
    if not all(isinstance(v, int) and not isinstance(v, bool) for v in (start_ms, end_ms)):
        raise _invalid("preview range must be integer milliseconds")
    if not 0 <= start_ms < end_ms <= duration:
        raise _invalid("preview range must satisfy 0 <= start_ms < end_ms <= duration_ms")
    clipped = copy.deepcopy(dict(score))
    clipped["duration_ms"] = end_ms - start_ms
    tempos = score["tempos"]
    active = [t for t in tempos if t["time_ms"] <= start_ms]
    rebased = [{"time_ms": 0, "bpm": active[-1]["bpm"]}]
    rebased += [{"time_ms": t["time_ms"] - start_ms, "bpm": t["bpm"]} for t in tempos if start_ms < t["time_ms"] < end_ms]
    clipped["tempos"] = rebased
    for track in clipped["tracks"]:
        notes = []
        for n in track["notes"]:
            begin, finish = n["start_ms"], n["start_ms"] + n["duration_ms"]
            if finish <= start_ms or begin >= end_ms:
                continue
            begin, finish = max(begin, start_ms), min(finish, end_ms)
            notes.append({**n, "start_ms": begin - start_ms, "duration_ms": finish - begin})
        track["notes"] = notes
    validate_score(clipped)
    return clipped


def audible_note_count(score: Mapping[str, Any]) -> int:
    return sum(len(t["notes"]) for t in score["tracks"] if not t["muted"] and t["volume"] > 0)


def vtt_timestamp(ms: int) -> str:
    hours, rest = divmod(int(ms), 3_600_000)
    minutes, rest = divmod(rest, 60_000)
    seconds, millis = divmod(rest, 1000)
    return f"{hours:02d}:{minutes:02d}:{seconds:02d}.{millis:03d}"


def _cue_text(text: str) -> str:
    text = " ".join(text.replace("\r", "\n").split("\n"))
    return text.replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;")


def lyrics_to_vtt(lyrics: Mapping[str, Any]) -> str:
    out = "WEBVTT\n"
    for line in lyrics["lines"]:
        out += (f"\n{line['id']}\n{vtt_timestamp(line['start_ms'])} --> {vtt_timestamp(line['end_ms'])}\n"
                f"{_cue_text(line['text'])}\n")
    return out


def write_vtt(lyrics: Mapping[str, Any], path: Path) -> Path:
    path = Path(path)
    path.write_bytes(lyrics_to_vtt(lyrics).encode("utf-8"))
    return path


def write_words(lyrics: Mapping[str, Any], path: Path) -> Path:
    """``words.json``: exactly the revision lyrics document (UTF-8, no NaN)."""
    path = Path(path)
    path.write_bytes(contract_json_dumps(lyrics).encode("utf-8"))
    return path


def write_json(value: Mapping[str, Any], path: Path) -> Path:
    path = Path(path)
    path.write_bytes(contract_json_dumps(value).encode("utf-8"))
    return path


def frames_for(duration_ms: int) -> int:
    """Sample frames of ``duration_ms`` at 44.1 kHz (rounded half up)."""
    return (duration_ms * SAMPLE_RATE + 500) // 1000


def render_accompaniment(score: Mapping[str, Any], soundfont: Path, workdir: Path, *, duration_ms: int, timeout: float,
                         cancel_event: threading.Event | None) -> Path:
    """MIDI -> FluidSynth WAV -> exact-length 44.1 kHz stereo s16 ``accompaniment.wav``."""
    workdir = Path(workdir)
    workdir.mkdir(parents=True, exist_ok=True)
    midi = workdir / "render.mid"
    try:
        midi_bytes = score_to_midi_bytes(score)
    except ValueError as exc:
        raise _invalid(str(exc)) from None
    midi.write_bytes(midi_bytes)
    rendered = fluidsynth.render(midi, soundfont, workdir / "rendered.wav", timeout=timeout, cancel_event=cancel_event)
    frames = frames_for(duration_ms)
    out = workdir / "accompaniment.wav"
    run_bounded(["ffmpeg", "-nostdin", "-y", "-i", str(rendered), "-af",
                 f"aresample={SAMPLE_RATE},aformat=sample_fmts=s16:channel_layouts=stereo,apad=whole_len={frames},atrim=end_sample={frames}",
                 "-ar", str(SAMPLE_RATE), "-ac", "2", "-c:a", "pcm_s16le", str(out)],
                timeout, cancel_event, failure_code="encode_failed")
    got = ffmpeg.decoded_duration_ms(ffmpeg.probe(out, timeout=timeout, cancel_event=cancel_event))
    if got != duration_ms:
        raise StageError("duration_drift", f"The rendered accompaniment is {got} ms, expected {duration_ms} ms", False)
    return out


def encode_audio(wav: Path, flac: Path, m4a: Path, *, timeout: float, cancel_event: threading.Event | None) -> None:
    """``accompaniment.flac`` (lossless) and ``accompaniment.m4a`` (AAC 192k, faststart)."""
    run_bounded(["ffmpeg", "-nostdin", "-y", "-i", str(wav), "-map", "0:a:0", "-c:a", "flac", "-map_metadata", "-1", str(flac)],
                timeout, cancel_event, failure_code="encode_failed")
    encode_aac(wav, m4a, timeout=timeout, cancel_event=cancel_event)


def encode_aac(wav: Path, m4a: Path, *, timeout: float, cancel_event: threading.Event | None) -> None:
    run_bounded(["ffmpeg", "-nostdin", "-y", "-i", str(wav), "-map", "0:a:0", "-c:a", "aac", "-b:a", "192k",
                 "-movflags", "+faststart", "-map_metadata", "-1", str(m4a)],
                timeout, cancel_event, failure_code="encode_failed")
