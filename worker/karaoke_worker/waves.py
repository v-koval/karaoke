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


def _read_mono(path: Path) -> tuple[np.ndarray, int]:
    try:
        with wave.open(str(path), "rb") as w:
            if w.getsampwidth() != 2:
                raise StageError("encode_failed", "Wave data needs 16-bit PCM audio", False)
            channels, rate = w.getnchannels(), w.getframerate()
            raw = np.frombuffer(w.readframes(w.getnframes()), dtype="<i2")
    except (wave.Error, EOFError) as exc:
        raise StageError("encode_failed", f"Unreadable audio for wave data: {exc}", False) from None
    mono = raw.reshape(-1, channels).astype(np.float32).mean(axis=1) / 32768.0
    return mono, rate


def encode_track(wav: Path, *, duration_ms: int) -> np.ndarray:
    """``frames * POINTS`` int8 samples; frame ``i`` is the waveform of ``[i/FPS, (i+1)/FPS)``."""
    mono, rate = _read_mono(Path(wav))
    frames = math.ceil(duration_ms * FPS / 1000)
    per_frame = rate / FPS
    out = np.zeros((frames, POINTS), dtype=np.int8)
    for i in range(frames):
        start = int(round(i * per_frame))
        end = int(round((i + 1) * per_frame))
        chunk = mono[start:end]
        if chunk.size == 0:
            continue
        bounds = np.linspace(0, chunk.size, POINTS + 1).astype(np.int64)
        for k in range(POINTS):
            seg = chunk[bounds[k]:bounds[k + 1]]
            if seg.size:
                peak = seg[np.argmax(np.abs(seg))]
                out[i, k] = np.clip(np.round(peak * 127), -127, 127)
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
