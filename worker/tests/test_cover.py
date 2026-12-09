"""Generated default cover (karaoke_worker.cover)."""
from __future__ import annotations

import os
import wave
from pathlib import Path

import numpy as np
import pytest

from karaoke_worker import cover
from karaoke_worker.adapters.base import StageError

FONT_DIR = Path(os.environ.get("COVER_FONT_DIR") or "/usr/share/fonts/truetype/dejavu")
needs_font = pytest.mark.skipif(
    not ((FONT_DIR / cover.FONT_REGULAR).is_file() and (FONT_DIR / cover.FONT_BOLD).is_file()),
    reason=f"DejaVu fonts not found in {FONT_DIR} (install fonts-dejavu-core or set COVER_FONT_DIR)",
)


def write_wav(path: Path, samples: np.ndarray, rate: int = 44100) -> Path:
    """Writes int16 stereo PCM; samples is (frames,) mono, duplicated to both channels."""
    stereo = np.repeat(np.asarray(samples, dtype="<i2")[:, None], 2, axis=1)
    with wave.open(str(path), "wb") as w:
        w.setnchannels(2)
        w.setsampwidth(2)
        w.setframerate(rate)
        w.writeframes(stereo.tobytes())
    return path


def ramp_wav(path: Path) -> Path:
    """Loudness rises over the song: a 440 Hz tone with a linear amplitude ramp."""
    t = np.arange(44100 * 2) / 44100
    return write_wav(path, np.sin(2 * np.pi * 440 * t) * np.linspace(0, 30000, t.size))


@pytest.mark.parametrize("color,expected", [
    ("#ff0000", "#ffaa00"), ("#2b1055", "#551051"), ("#14141f", "#1b141f"),
    ("#808080", "#808080"), ("#f2c14e", "#b6f24e"), ("#0f2a3d", "#130f3d"), ("#FF0000", "#ffaa00"),
])
def test_rotate_hue_by_40_degrees_keeps_lightness_and_saturation(color, expected):
    assert cover.rotate_hue(color) == expected


def test_ray_lengths_follow_loudness(tmp_path):
    lengths = cover.ray_lengths(ramp_wav(tmp_path / "a.wav"))
    assert len(lengths) == cover.RAYS == 96
    assert lengths[0] == pytest.approx(cover.MIN_RAY, abs=2)
    assert max(lengths) == pytest.approx(cover.MIN_RAY + cover.RAY_RANGE)
    assert lengths[-1] == pytest.approx(cover.MIN_RAY + cover.RAY_RANGE, abs=1)
    assert lengths[10] < lengths[50] < lengths[90]
    assert all(cover.MIN_RAY <= v <= cover.MIN_RAY + cover.RAY_RANGE for v in lengths)


def test_ray_lengths_of_silence_are_an_even_ring(tmp_path):
    lengths = cover.ray_lengths(write_wav(tmp_path / "s.wav", np.zeros(44100)))
    assert lengths == [cover.MIN_RAY] * 96


def test_ray_lengths_of_a_mix_shorter_than_the_ray_count(tmp_path):
    lengths = cover.ray_lengths(write_wav(tmp_path / "t.wav", np.full(10, 1000)))
    assert len(lengths) == 96 and max(lengths) == cover.MIN_RAY + cover.RAY_RANGE


def _empty_wav(path: Path) -> None:
    write_wav(path, np.zeros(0))


def _not_a_wave(path: Path) -> None:
    path.write_bytes(b"RIFF not a wave")


@pytest.mark.parametrize("make", [_empty_wav, _not_a_wave])
def test_ray_lengths_refuse_unreadable_or_empty_mix(tmp_path, make):
    path = tmp_path / "bad.wav"
    make(path)
    with pytest.raises(StageError) as err:
        cover.ray_lengths(path)
    assert err.value.code == "encode_failed"
