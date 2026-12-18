"""Browser-drawn wave data: ``visualizer/waves.json``.

Replaces the FFmpeg ``showwaves`` line once burned into the visualizer video.
For every 1/FPS s frame the track's mono mix is reduced to POINTS signed
int8 values (the peak of each segment of the frame, sign kept), so the
player can draw the same picture at any opacity, or not at all.
"""

from __future__ import annotations

import base64
import json
import math
import wave
from pathlib import Path

import numpy as np

from .adapters.base import StageError

FPS = 30
POINTS = 64
VERSION = 1


# Frames decoded and reduced per step: ~10 s of audio, a few MB at most.
_BLOCK_FRAMES = 300


def _frame_bounds(frames: int, rate: int) -> np.ndarray:
    """Sample index where each frame starts, plus the end of the last: frame ``i`` is
    ``[round(i * rate / FPS), round((i + 1) * rate / FPS))``."""
    return np.round(np.arange(frames + 1) * (rate / FPS)).astype(np.int64)


def _reduce_block(mono: np.ndarray, starts: np.ndarray, sizes: np.ndarray) -> np.ndarray:
    """``len(starts) x POINTS`` int8 peaks of the frames whose samples ``mono`` holds.

    ``starts`` are frame starts relative to ``mono`` and ``sizes`` the frames'
    available sample counts; together they tile ``mono`` exactly. Each frame is
    split at ``linspace(0, size, POINTS + 1)`` (truncated), and each segment
    keeps its first sample of greatest magnitude, sign included.
    """
    # Frames have at most a few distinct sizes (rate/FPS rounded, or a short tail):
    # one exact linspace per size, as the per-frame definition computes it.
    offsets = np.empty((sizes.size, POINTS + 1), dtype=np.int64)
    for size in np.unique(sizes):
        offsets[sizes == size] = np.linspace(0, size, POINTS + 1).astype(np.int64)
    seg_start = starts[:, None] + offsets[:, :-1]
    seg_size = offsets[:, 1:] - offsets[:, :-1]
    out = np.zeros(seg_start.shape, dtype=np.int8)
    nonempty = seg_size > 0
    if not nonempty.any():
        return out
    idx = seg_start[nonempty]
    size = seg_size[nonempty]
    mag = np.abs(mono)
    peak = np.maximum.reduceat(mag, idx)
    positions = np.arange(mono.size, dtype=np.int64)
    first = np.minimum.reduceat(np.where(mag == np.repeat(peak, size), positions, mono.size), idx)
    out[nonempty] = np.clip(np.round(mono[first] * 127), -127, 127)
    return out


def encode_track(wav: Path, *, duration_ms: int) -> np.ndarray:
    """``frames * POINTS`` int8 samples; frame ``i`` is the waveform of ``[i/FPS, (i+1)/FPS)``.

    The WAV is read and reduced ``_BLOCK_FRAMES`` frames at a time, so memory
    stays flat for any song length. Frames past the end of the audio are silent.
    """
    frames = math.ceil(duration_ms * FPS / 1000)
    out = np.zeros((frames, POINTS), dtype=np.int8)
    try:
        with wave.open(str(wav), "rb") as w:
            if w.getsampwidth() != 2:
                raise StageError("encode_failed", "Wave data needs 16-bit PCM audio", False)
            channels, rate = w.getnchannels(), w.getframerate()
            available = w.getnframes()
            bounds = _frame_bounds(frames, rate)
            for first in range(0, frames, _BLOCK_FRAMES):
                last = min(first + _BLOCK_FRAMES, frames)
                lo = int(bounds[first])
                if lo >= available:
                    break
                hi = min(int(bounds[last]), available)
                raw = np.frombuffer(w.readframes(hi - lo), dtype="<i2")
                got = raw.size // channels
                mono = raw[: got * channels].reshape(-1, channels).astype(np.float32).mean(axis=1) / np.float32(32768.0)
                starts = bounds[first:last]
                sizes = np.clip(np.minimum(bounds[first + 1:last + 1], lo + got) - starts, 0, None)
                out[first:last] = _reduce_block(mono, starts - lo, sizes)
                if got < hi - lo:
                    break
    except (wave.Error, EOFError) as exc:
        raise StageError("encode_failed", f"Unreadable audio for wave data: {exc}", False) from None
    return out.reshape(-1)


def _b64(samples: np.ndarray) -> str:
    return base64.b64encode(samples.astype(np.int8).tobytes()).decode("ascii")


def write_waves(accompaniment: Path, original: Path | None, out: Path, *, duration_ms: int, color: str) -> Path:
    tracks = {"accompaniment": _b64(encode_track(accompaniment, duration_ms=duration_ms))}
    if original is not None:
        tracks["original"] = _b64(encode_track(original, duration_ms=duration_ms))
    doc = {"version": VERSION, "fps": FPS, "points": POINTS, "frames": math.ceil(duration_ms * FPS / 1000),
           "color": color, "tracks": tracks}
    out = Path(out)
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps(doc, separators=(",", ":")), "utf-8")
    return out
