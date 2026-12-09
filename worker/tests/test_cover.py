"""Generated default cover (karaoke_worker.cover)."""
from __future__ import annotations

import os
import wave
from pathlib import Path

import numpy as np
import pytest
from PIL import Image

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


# ---- render_cover ----

VIS = {"schema_version": 1, "theme": "dark", "background": "#2b1055", "foreground": "#ffffff", "show_wave": True}


def draw(tmp_path, wav=None, **over):
    kw = {"visualizer": VIS, "title": "Звезда по имени Солнце", "artist": "Кино", "font_dir": FONT_DIR}
    kw.update(over)
    out = tmp_path / f"cover-{len(list(tmp_path.iterdir()))}.jpg"
    return cover.render_cover(wav or ramp_wav(tmp_path / "mix.wav"), out, **kw)


def near(pixel, color, tol):
    return all(abs(a - b) <= tol for a, b in zip(pixel, color))


def fg_pixels(img, box):
    """Count of near-white pixels in box (left, top, right, bottom)."""
    arr = np.asarray(img.crop(box).convert("RGB"), dtype=np.int16)
    return int((arr.min(axis=2) > 200).sum())


@needs_font
def test_cover_is_a_720_rgb_jpeg_with_the_gradient_corners(tmp_path):
    img = Image.open(draw(tmp_path))
    assert (img.format, img.mode, img.size) == ("JPEG", "RGB", (720, 720))
    assert near(img.getpixel((3, 3)), (0x2b, 0x10, 0x55), 6)
    assert near(img.getpixel((716, 716)), (0x55, 0x10, 0x51), 6)


@needs_font
def test_cover_is_deterministic_and_follows_the_song(tmp_path):
    a, b = draw(tmp_path), draw(tmp_path)
    assert a.read_bytes() == b.read_bytes()
    silent = draw(tmp_path, wav=write_wav(tmp_path / "silent.wav", np.zeros(44100)))
    assert silent.read_bytes() != a.read_bytes()


@needs_font
def test_cover_draws_the_wave_and_cyrillic_text(tmp_path):
    img = Image.open(draw(tmp_path))
    assert fg_pixels(img, (328, 20, 690, 380)) > 2000   # ring and rays
    assert fg_pixels(img, (40, 380, 680, 680)) > 2000   # title and artist
    assert fg_pixels(img, (0, 0, 300, 300)) == 0         # empty top-left


@needs_font
def test_cover_handles_a_long_title_without_artist_and_silence(tmp_path):
    out = draw(tmp_path, wav=write_wav(tmp_path / "silent.wav", np.zeros(1000)),
               title="Очень " * 60 + "длинное название", artist="  ")
    img = Image.open(out)
    assert img.size == (720, 720)
    assert fg_pixels(img, (40, 380, 680, 680)) > 2000


@needs_font
def test_title_layout_shrinks_then_ellipsizes():
    bold = FONT_DIR / cover.FONT_BOLD
    size, lines = cover.title_layout("Калинка", bold)
    assert (size, lines) == (cover.TITLE_MAX_SIZE, ["Калинка"])
    size, lines = cover.title_layout("Слово " * 12, bold)
    assert size < cover.TITLE_MAX_SIZE and len(lines) <= 3
    size, lines = cover.title_layout("Слово " * 200, bold)
    assert size == cover.TITLE_MIN_SIZE and len(lines) == 3 and lines[-1].endswith("…")
    size, lines = cover.title_layout("Ш" * 80, bold)  # one word wider than the box breaks by characters
    assert len(lines) == 3 and lines[-1].endswith("…")


def test_cover_without_fonts_fails_with_the_path(tmp_path):
    with pytest.raises(StageError) as err:
        draw(tmp_path, font_dir=tmp_path / "no-fonts")
    assert err.value.code == "encode_failed"
    assert "Cover font not found:" in err.value.message and "no-fonts" in err.value.message


def test_cover_refuses_an_empty_title(tmp_path):
    with pytest.raises(StageError) as err:
        draw(tmp_path, title="   ", font_dir=tmp_path)
    assert err.value.code == "invalid_input"


# ---- review fixes ----

def _truncated(tmp_path, cut):
    path = ramp_wav(tmp_path / "full.wav")
    data = path.read_bytes()
    bad = tmp_path / "cut.wav"
    bad.write_bytes(data[:cut])
    return bad


@pytest.mark.parametrize("cut", [100045, 100046])  # mid-sample (odd) and frame-aligned (even) truncation
def test_ray_lengths_refuse_a_truncated_mix(tmp_path, cut):
    with pytest.raises(StageError) as err:
        cover.ray_lengths(_truncated(tmp_path, cut))
    assert err.value.code == "encode_failed"


@pytest.mark.parametrize("colors", [{"background": "#ggg000", "foreground": "#ffffff"},
                                    {"background": "#2b1055", "foreground": "red"}])
def test_cover_refuses_malformed_colours(tmp_path, colors):
    with pytest.raises(StageError) as err:
        draw(tmp_path, visualizer=colors, font_dir=tmp_path)
    assert err.value.code == "invalid_input"


def test_cover_refuses_a_corrupt_font_without_searching_elsewhere(tmp_path):
    fonts = tmp_path / "fonts"
    fonts.mkdir()
    for name in (cover.FONT_REGULAR, cover.FONT_BOLD):
        (fonts / name).write_bytes(b"not a font")
    with pytest.raises(StageError) as err:
        draw(tmp_path, font_dir=fonts)
    assert err.value.code == "encode_failed"
    assert "Cover font cannot be loaded:" in err.value.message


def test_font_loading_never_uses_pillow_name_search(monkeypatch, tmp_path):
    # ImageFont.truetype falls back to same-named files in system font folders;
    # the cover must load exactly the configured file.
    monkeypatch.setattr(cover.ImageFont, "truetype", lambda *a, **k: pytest.fail("truetype searches other folders"))
    with pytest.raises(StageError):
        cover._load(tmp_path / "missing.ttf", 40)


@needs_font
@pytest.mark.parametrize("title", ["W" * 500, "Ш" * 500, "Слово " * 83])
def test_title_layout_of_a_500_character_title_is_fast(title):
    import time
    start = time.monotonic()
    size, lines = cover.title_layout(title, FONT_DIR / cover.FONT_BOLD)
    assert time.monotonic() - start < 2.0
    assert size == cover.TITLE_MIN_SIZE and len(lines) == 3 and lines[-1].endswith("…")
