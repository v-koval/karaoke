"""The original track: the source's own audio, published as ``audio/original.m4a``.

Decoded to the same exact-length 44.1 kHz stereo s16 WAV as the
accompaniment, so both tracks share one timeline in the player.

Timeline: the production timeline is the ingest WAV (``ffmpeg.ingest``), which
transcription, separation and the score all read. Ingest decodes the first
audio stream from its first sample and ignores its ``start_time`` relative to
the picture (no seek, no ``-copyts``, no ``aresample=async`` padding), so an
audio stream that starts after the picture loses that lead-in. The original is
decoded with the same input/stream options (``ffmpeg.audio_input_args``) and
only sample-counting filters (resample, pad/trim to the production length), so
its sample 0 is ingest's sample 0: it lines up with the captions and the
backing track. Verified with real FFmpeg: an MP4 whose audio starts 1.5 s
after the picture decodes bit-identically through both commands.
"""

from __future__ import annotations

import threading
from pathlib import Path
from typing import Any, Mapping

from .adapters import ffmpeg
from .adapters.base import StageError, run_bounded
from .package import SAMPLE_RATE, frames_for


def has_audio(probe: Mapping[str, Any]) -> bool:
    return any(s.get("codec_type") == "audio" for s in probe.get("streams", []))


def decode_command(source: Path, out: Path, *, duration_ms: int) -> list[str]:
    frames = frames_for(duration_ms)
    return ["ffmpeg", "-nostdin", "-y", *ffmpeg.audio_input_args(source), "-vn", "-af",
            f"aresample={SAMPLE_RATE},aformat=sample_fmts=s16:channel_layouts=stereo,"
            f"apad=whole_len={frames},atrim=end_sample={frames}",
            "-ar", str(SAMPLE_RATE), "-ac", "2", "-c:a", "pcm_s16le", str(out)]


def decode_wav(source: Path, out: Path, *, duration_ms: int, timeout: float,
               cancel_event: threading.Event | None) -> Path:
    out = Path(out)
    out.parent.mkdir(parents=True, exist_ok=True)
    run_bounded(decode_command(source, out, duration_ms=duration_ms), timeout, cancel_event, failure_code="encode_failed")
    got = ffmpeg.decoded_duration_ms(ffmpeg.probe(out, timeout=timeout, cancel_event=cancel_event))
    if got != duration_ms:
        raise StageError("duration_drift", f"The original audio is {got} ms, expected {duration_ms} ms", False)
    return out
