"""FFprobe inspection and FFmpeg normalization to the working WAV.

Ingest probes the source with JSON output first, so missing audio, an unknown
duration or a header duration over the limit are rejected before any full
decode. The first audio stream is then decoded to 44.1 kHz stereo 16-bit PCM
(``working.wav``) with an output cap of the limit plus one second, and the
result is probed again: its exact PCM sample count is the authoritative
duration, checked against the limit (header estimates can be badly wrong).
"""

from __future__ import annotations

import json
import math
import threading
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

from .base import MAX_CAPTURE, StageError, run_bounded

SAMPLE_RATE = 44100
CHANNELS = 2
WORKING_NAME = "working.wav"
DECODE_MARGIN_MS = 1000  # decode cap is max_duration_ms + this
_PROBE_CAPTURE = 1 << 20  # ffprobe JSON for files with many streams/chapters


@dataclass(frozen=True)
class IngestResult:
    path: Path
    duration_ms: int
    media_kind: str  # "audio" | "video"
    technical: dict[str, Any] = field(default_factory=dict)


def probe(path: Path, *, timeout: float, cancel_event: threading.Event | None) -> dict:
    command = ["ffprobe", "-v", "error", "-show_streams", "-show_format", "-of", "json", str(path)]
    done = run_bounded(command, timeout, cancel_event, failure_code="unsupported_media", max_capture=_PROBE_CAPTURE)
    try:
        body = json.loads(done.stdout.decode("utf-8"))
    except (UnicodeDecodeError, ValueError):
        raise StageError("invalid_probe", "FFprobe did not return valid JSON", False) from None
    if not isinstance(body, dict) or not isinstance(body.get("streams", []), list) or not isinstance(body.get("format", {}), dict):
        raise StageError("invalid_probe", "FFprobe JSON has an unexpected shape", False)
    body.setdefault("streams", [])
    body.setdefault("format", {})
    if not all(isinstance(s, dict) for s in body["streams"]):
        raise StageError("invalid_probe", "FFprobe JSON has an unexpected shape", False)
    return body


def _seconds(value: Any) -> float | None:
    try:
        v = float(value)
    except (TypeError, ValueError):
        return None
    return v if math.isfinite(v) else None


def _int(value: Any) -> int | None:
    try:
        return int(value)
    except (TypeError, ValueError):
        return None


def _text(value: Any, limit: int = 64) -> str | None:
    return value[:limit] if isinstance(value, str) and value else None


def _compact(d: dict) -> dict:
    return {k: v for k, v in d.items() if v is not None}


def audio_streams(body: dict) -> list[dict]:
    return [s for s in body["streams"] if s.get("codec_type") == "audio"]


def _is_video(stream: dict) -> bool:
    disposition = stream.get("disposition") if isinstance(stream.get("disposition"), dict) else {}
    return stream.get("codec_type") == "video" and not disposition.get("attached_pic")


def duration_ms(body: dict) -> int:
    """Duration from the container, else the first audio stream."""
    audio = audio_streams(body)
    for candidate in (body["format"].get("duration"), audio[0].get("duration") if audio else None):
        seconds = _seconds(candidate)
        if seconds is not None and seconds > 0:
            ms = int(round(seconds * 1000))
            if ms > 0:
                return ms
    raise StageError("invalid_duration", "The media duration is unknown or not positive", False)


def summarize(body: dict) -> tuple[int, str, dict]:
    """Return (duration_ms, media_kind, technical summary) of a probed source.

    The summary holds a few scalar fields only; container tags and other
    free-form metadata are deliberately left out.
    """
    audio = audio_streams(body)
    if not audio:
        raise StageError("missing_audio", "The source has no audio stream", False)
    ms = duration_ms(body)
    video = next((s for s in body["streams"] if _is_video(s)), None)
    first = audio[0]
    technical = _compact({
        "format_name": _text(body["format"].get("format_name"), 128),
        "duration_ms": ms,
        "bit_rate": _int(body["format"].get("bit_rate")),
        "size_bytes": _int(body["format"].get("size")),
        "audio_streams": len(audio),
        "audio": _compact({
            "codec_name": _text(first.get("codec_name")),
            "sample_rate": _int(first.get("sample_rate")),
            "channels": _int(first.get("channels")),
            "channel_layout": _text(first.get("channel_layout")),
        }),
    })
    if video is not None:
        technical["video"] = _compact({"codec_name": _text(video.get("codec_name")), "width": _int(video.get("width")),
                                       "height": _int(video.get("height"))})
    return ms, ("video" if video is not None else "audio"), technical


def audio_input_args(source: Path) -> list[str]:
    """Input and stream selection of every decode of a source's audio onto the production timeline.

    The source's first audio stream, decoded from its first sample: no seek,
    no ``-copyts`` and no timestamp-based padding, so the stream's
    ``start_time`` (e.g. audio that begins after the picture) is not honoured
    and sample 0 of the output is the stream's first decoded sample. Ingest
    defines the production timeline this way; the original track
    (``original.decode_command``) must decode identically to line up with it.
    """
    return ["-i", str(source), "-map", "0:a:0"]


def ingest(source: Path, workdir: Path, *, max_duration_ms: int, max_source_bytes: int, timeout: float,
           cancel_event: threading.Event | None) -> IngestResult:
    """Validate ``source`` and normalize its first audio stream to ``workdir/working.wav``."""
    source, workdir = Path(source), Path(workdir)
    size = source.stat().st_size
    if size <= 0:
        raise StageError("unsupported_media", "The source is empty", False)
    if size > max_source_bytes:
        raise StageError("source_too_large", f"The source is {size} bytes; the limit is {max_source_bytes}", False)
    # The container/header duration is only an early, cheap rejection: it can be
    # far too short (e.g. VBR MP3 without a Xing header), so it is never final.
    header_ms, media_kind, technical = summarize(probe(source, timeout=timeout, cancel_event=cancel_event))
    if header_ms > max_duration_ms:
        raise StageError("duration_exceeded", f"The media is {header_ms} ms long; the limit is {max_duration_ms} ms", False)

    workdir.mkdir(parents=True, exist_ok=True)
    working = workdir / WORKING_NAME
    # Output-side cap: decoding stops at limit + 1 s even when the header lies,
    # so an over-limit source yields a decoded duration above the limit.
    cap = f"{(max_duration_ms + DECODE_MARGIN_MS) / 1000:.3f}"
    run_bounded(["ffmpeg", "-nostdin", "-y", *audio_input_args(source), "-ar", str(SAMPLE_RATE), "-ac", str(CHANNELS),
                 "-sample_fmt", "s16", "-t", cap, str(working)], timeout, cancel_event, failure_code="decode_failed", max_capture=MAX_CAPTURE)
    if not working.is_file() or working.stat().st_size == 0:
        raise StageError("invalid_output", "FFmpeg produced no working audio", False)
    ms = decoded_duration_ms(probe(working, timeout=timeout, cancel_event=cancel_event))
    if ms > max_duration_ms:
        raise StageError("duration_exceeded", f"The decoded audio is over the {max_duration_ms} ms limit", False)
    technical["duration_ms"] = ms
    return IngestResult(path=working, duration_ms=ms, media_kind=media_kind, technical=technical)


def decoded_pcm_frames(body: dict) -> int:
    """Exact sample-frame count of one decoded 44.1 kHz stereo PCM stream."""
    streams = audio_streams(body)
    ok = (len(streams) == 1 and streams[0].get("codec_name") == "pcm_s16le" and _int(streams[0].get("sample_rate")) == SAMPLE_RATE
          and _int(streams[0].get("channels")) == CHANNELS)
    if not ok:
        raise StageError("invalid_output", "The working audio is not 44.1 kHz stereo 16-bit PCM", False)
    frames = streams[0].get("duration_ts")
    if streams[0].get("time_base") != f"1/{SAMPLE_RATE}" or not isinstance(frames, int) or isinstance(frames, bool) or frames < 0:
        raise StageError("invalid_output", "The working audio has no exact PCM sample count", False)
    return frames


def decoded_duration_ms(body: dict) -> int:
    """Authoritative duration of decoded PCM, rounded half up to milliseconds."""
    frames = decoded_pcm_frames(body)
    ms = (frames * 1000 + SAMPLE_RATE // 2) // SAMPLE_RATE
    if ms <= 0:
        raise StageError("invalid_duration", "The decoded audio is empty", False)
    return ms
