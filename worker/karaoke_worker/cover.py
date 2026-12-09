"""Generated default package cover.

A production without an uploaded cover gets a 720x720 JPEG drawn here (see
docs/superpowers/specs/2026-12-09-generated-cover-design.md): a diagonal
gradient from the theme background to the same colour with its hue rotated by
40 degrees, a ring of 96 rays whose lengths follow the loudness (RMS) of the
final mix over the whole song, and the title and artist in DejaVu Sans. The
same inputs always give the same bytes: no randomness, no clock.
"""
from __future__ import annotations

import colorsys
import wave
from pathlib import Path

import numpy as np

from .adapters.base import StageError

SIZE = 720
HUE_SHIFT = 40.0
RAYS = 96
MIN_RAY, RAY_RANGE = 8.0, 112.0
_CHUNK_FRAMES = 1 << 16
FONT_REGULAR, FONT_BOLD = "DejaVuSans.ttf", "DejaVuSans-Bold.ttf"


def _rgb(hex_color: str) -> tuple[int, int, int]:
    return tuple(int(hex_color[i:i + 2], 16) for i in (1, 3, 5))  # type: ignore[return-value]


def rotate_hue(hex_color: str, degrees: float = HUE_SHIFT) -> str:
    """The colour with its HSL hue rotated; saturation and lightness kept."""
    r, g, b = (c / 255 for c in _rgb(hex_color))
    h, l, s = colorsys.rgb_to_hls(r, g, b)
    r, g, b = colorsys.hls_to_rgb((h + degrees / 360) % 1.0, l, s)
    return "#%02x%02x%02x" % tuple(round(c * 255) for c in (r, g, b))


def _wave_failed(message: str) -> StageError:
    return StageError("encode_failed", f"Cover wave: {message}", False)


def ray_lengths(wav_path: Path, count: int = RAYS) -> list[float]:
    """Ray lengths (px) from the RMS of `count` equal parts of a 16-bit PCM mix.

    The file is streamed in chunks, so a long song is never held in memory.
    """
    try:
        with wave.open(str(wav_path), "rb") as w:
            channels, width, total = w.getnchannels(), w.getsampwidth(), w.getnframes()
            if width != 2 or channels < 1:
                raise _wave_failed(f"the mix is not 16-bit PCM ({width * 8}-bit, {channels} channels)")
            if total == 0:
                raise _wave_failed("the mix has no samples")
            sums, counts, pos = np.zeros(count), np.zeros(count), 0
            while pos < total:
                raw = w.readframes(_CHUNK_FRAMES)
                if not raw:
                    break
                s = np.frombuffer(raw, dtype="<i2")
                frames = s.size // channels
                mono = s[: frames * channels].reshape(frames, channels).astype(np.float64).mean(axis=1)
                idx = np.minimum((np.arange(pos, pos + frames, dtype=np.int64) * count) // total, count - 1)
                sums += np.bincount(idx, weights=mono * mono, minlength=count)
                counts += np.bincount(idx, minlength=count)
                pos += frames
    except StageError:
        raise
    except (wave.Error, EOFError, OSError) as exc:
        raise _wave_failed(f"cannot read the mix ({exc})") from None
    if pos == 0:
        raise _wave_failed("the mix has no samples")
    rms = np.sqrt(sums / np.maximum(counts, 1))
    peak = float(rms.max())
    norm = rms / peak if peak > 0 else np.zeros(count)
    return [MIN_RAY + RAY_RANGE * float(v) for v in norm]
