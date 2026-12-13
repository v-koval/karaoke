"""Generated default cover (karaoke_worker.cover)."""
from __future__ import annotations

import hashlib
import math
import os
import struct
import wave
from pathlib import Path

import numpy as np
import pytest
from PIL import Image, ImageFilter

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


# ---- overlay cover and frame background (found images) ----

RED = (220, 40, 40)
CREDIT = "A · CC BY 2.0"


def write_image(path: Path, color=RED, size=(900, 600)) -> Path:
    Image.new("RGB", size, color).save(path)
    return path


def overlay(tmp_path, image=None, **over):
    kw = {"visualizer": VIS, "title": "Звезда по имени Солнце", "artist": "Кино", "credit": "", "font_dir": FONT_DIR}
    kw.update(over)
    out = tmp_path / f"overlay-{len(list(tmp_path.iterdir()))}.jpg"
    image = image or write_image(tmp_path / "source.png")
    return cover.render_overlay_cover(image, ramp_wav(tmp_path / "mix.wav"), out, **kw)


def frame(tmp_path, image=None, **over):
    kw = {"visualizer": VIS, "credit": "", "font_dir": FONT_DIR}
    kw.update(over)
    out = tmp_path / f"frame-{len(list(tmp_path.iterdir()))}.png"
    return cover.frame_background(image or write_image(tmp_path / "source.png"), out, **kw)


def region(path: Path, box) -> np.ndarray:
    return np.asarray(Image.open(path).convert("RGB").crop(box), dtype=np.float64)


@needs_font
def test_overlay_cover_is_a_deterministic_720_jpeg(tmp_path):
    a, b = overlay(tmp_path), overlay(tmp_path)
    img = Image.open(a)
    assert (img.format, img.mode, img.size) == ("JPEG", "RGB", (720, 720))
    assert a.read_bytes() == b.read_bytes()


@needs_font
def test_overlay_cover_scrim_darkens_bottom_left_and_keeps_top_right(tmp_path):
    out = overlay(tmp_path)
    bottom_left = region(out, (0, 690, 40, 720)).mean(axis=(0, 1))
    assert bottom_left.sum() < sum(RED) * 0.6  # 80 % theme background over the image
    r, g, b = Image.open(out).convert("RGB").getpixel((717, 2))
    assert r > g and r > b  # only 25 % scrim at the top-right corner


@needs_font
def test_overlay_cover_draws_the_wave_and_text(tmp_path):
    img = Image.open(overlay(tmp_path))
    assert fg_pixels(img, (328, 20, 690, 380)) > 2000
    assert fg_pixels(img, (40, 380, 680, 680)) > 2000


@needs_font
def test_overlay_cover_draws_the_credit_bottom_right(tmp_path):
    plain, credited = overlay(tmp_path), overlay(tmp_path, credit=CREDIT)
    box = (520, 696, 720, 720)
    assert np.abs(region(plain, box) - region(credited, box)).max() > 40


@needs_font
def test_overlay_cover_of_an_unreadable_image_fails(tmp_path):
    bad = tmp_path / "bad.png"
    bad.write_bytes(b"not an image")
    with pytest.raises(StageError) as err:
        overlay(tmp_path, image=bad)
    assert err.value.code == "encode_failed" and not err.value.retryable


def test_frame_background_is_a_deterministic_1280x720_png(tmp_path):
    a, b = frame(tmp_path), frame(tmp_path)
    img = Image.open(a)
    assert (img.format, img.mode, img.size) == ("PNG", "RGB", (1280, 720))
    assert a.read_bytes() == b.read_bytes()


def test_frame_background_blurs_the_image(tmp_path):
    checker = (np.indices((360, 640)).sum(axis=0) % 2 * 255).astype(np.uint8)
    src = tmp_path / "checker.png"
    Image.fromarray(checker, "L").convert("RGB").save(src)
    source_std = np.asarray(Image.open(src).convert("L"), dtype=np.float64)[100:260, 200:440].std()
    out = frame(tmp_path, image=src)
    blurred_std = np.asarray(Image.open(out).convert("L"), dtype=np.float64)[200:520, 400:880].std()
    assert source_std > 100 and blurred_std < source_std / 20


@needs_font
def test_frame_background_draws_the_credit_bottom_right(tmp_path):
    plain, credited = frame(tmp_path), frame(tmp_path, credit=CREDIT)
    box = (1080, 696, 1280, 720)
    assert np.abs(region(plain, box) - region(credited, box)).max() > 40


def test_frame_background_of_an_unreadable_image_fails(tmp_path):
    bad = tmp_path / "bad.png"
    bad.write_bytes(b"not an image")
    with pytest.raises(StageError) as err:
        frame(tmp_path, image=bad)
    assert err.value.code == "encode_failed" and not err.value.retryable


# ---- review follow-ups: legibility, credit, safer decoding ----

# The generated cover rendered before the overlay work (commit dead8c9) with
# these exact DejaVu files; the overlay changes must not move a single byte.
PINNED_FONTS = {
    cover.FONT_REGULAR: "3fdf69cabf06049ea70a00b5919340e2ce1e6d02b0cc3c4b44fb6801bd1e0d22",
    cover.FONT_BOLD: "b184b89e3c1075f22f6b71575b6fc20d4972b3cfd3b23322ca6fd596dcaef167",
}
PINNED_GENERATED_COVER = "673617214536b590b2509edb9fdbcf9418c6cd4f9a08f2635a7382261590ab52"


def _font_digest(name: str) -> str | None:
    path = FONT_DIR / name
    return hashlib.sha256(path.read_bytes()).hexdigest() if path.is_file() else None


@pytest.mark.skipif(any(_font_digest(n) != h for n, h in PINNED_FONTS.items()),
                    reason="pinned hash is for the DejaVu files shipped with matplotlib (set COVER_FONT_DIR to them)")
def test_generated_cover_bytes_are_unchanged(tmp_path):
    out = cover.render_cover(ramp_wav(tmp_path / "h.wav"), tmp_path / "g.jpg",
                             visualizer={"background": "#2b1055", "foreground": "#ffffff"},
                             title="Звезда по имени Солнце", artist="Кино", font_dir=FONT_DIR)
    assert hashlib.sha256(out.read_bytes()).hexdigest() == PINNED_GENERATED_COVER


def _scrim_only(x: int, y: int, src=(255, 255, 255), bg=(0x2b, 0x10, 0x55)) -> np.ndarray:
    t = ((cover.SIZE - 1 - x) + y) / (2 * (cover.SIZE - 1))
    a = cover.SCRIM_TOP_RIGHT + (cover.SCRIM_BOTTOM_LEFT - cover.SCRIM_TOP_RIGHT) * t
    return np.asarray(src, dtype=np.float64) * (1 - a) + np.asarray(bg, dtype=np.float64) * a


@needs_font
def test_overlay_cover_shadows_the_wave_over_a_bright_image(tmp_path, monkeypatch):
    monkeypatch.setattr(cover, "DISC_ALPHA", 0.0)  # the shadow alone; the disc has its own test
    out = overlay(tmp_path, image=write_image(tmp_path / "white.png", color=(255, 255, 255)))
    img = Image.open(out).convert("RGB")
    arr = np.asarray(img, dtype=np.float64)
    # The 2 px band just outside the wave's shapes (the foreground is near white).
    fg = Image.fromarray(((arr.min(axis=2) > 235) * 255).astype(np.uint8))
    band = (np.asarray(fg.filter(ImageFilter.MaxFilter(5))) > 0) & (np.asarray(fg) == 0)
    band[:, :320] = False
    band[400:, :] = False  # the wave only, not the text
    ys, xs = np.nonzero(band)
    scrim = np.stack([_scrim_only(x, y) for x, y in zip(xs, ys)])
    # Measured: no shadow 1.09 (antialiased edges), 60 % / 6 px 0.909, 85 % / 4 px 0.839.
    assert arr[band].sum() / scrim.sum() < 0.87
    far = (700, 360)  # far from any shape: scrim only
    assert np.abs(np.asarray(img.getpixel(far)) - _scrim_only(*far)).max() <= 6


@needs_font
def test_overlay_cover_darkens_a_soft_disc_behind_the_wave(tmp_path):
    out = overlay(tmp_path, image=write_image(tmp_path / "white.png", color=(255, 255, 255)))
    img = Image.open(out).convert("RGB")
    cx, cy = cover.WAVE_CENTER
    # 30 degrees clockwise from 12 o'clock the ramp's rays are short (tips near r = 76):
    # r = 140 is inside the disc but clear of every ray and its shadow.
    inside = (round(cx + 140 * math.sin(math.radians(30))), round(cy - 140 * math.cos(math.radians(30))))
    assert sum(img.getpixel(inside)) <= 0.6 * _scrim_only(*inside).sum()
    for outside in ((cx - 244, cy), (700, 360)):  # r > 216: scrim only
        assert math.hypot(outside[0] - cx, outside[1] - cy) > cover.DISC_OUTER_RADIUS
        assert np.abs(np.asarray(img.getpixel(outside)) - _scrim_only(*outside)).max() <= 6


LONG_CREDIT = "Очень Длинное Имя Автора Фотографии Из Openverse · CC BY-SA 4.0"


@needs_font
def test_credit_truncation_keeps_the_licence():
    font = cover._load(FONT_DIR / cover.FONT_REGULAR, cover.CREDIT_SIZE)
    width = cover.SIZE * cover.SCALE / 2
    text = cover._fit_credit(LONG_CREDIT, font, width)
    assert text.endswith("… · CC BY-SA 4.0") and text.startswith("Очень")
    assert font.getlength(text) <= width
    assert cover._fit_credit("Ann · CC BY 2.0", font, width) == "Ann · CC BY 2.0"


@needs_font
def test_credit_without_room_for_the_licence_is_ellipsized_whole():
    font = cover._load(FONT_DIR / cover.FONT_REGULAR, cover.FRAME_CREDIT_SIZE, scale=1)
    narrow = font.getlength("CC BY-SA")
    text = cover._fit_credit(LONG_CREDIT, font, narrow)
    assert text.endswith("…") and font.getlength(text) <= narrow
    no_licence = cover._fit_credit("Очень " * 40, font, 200)
    assert no_licence.endswith("…") and font.getlength(no_licence) <= 200


@needs_font
def test_overlay_and_frame_credits_end_with_the_licence(tmp_path, monkeypatch):
    seen = []
    real = cover._fit_credit
    monkeypatch.setattr(cover, "_fit_credit", lambda *a: seen.append(real(*a)) or seen[-1])
    overlay(tmp_path, credit=LONG_CREDIT)
    frame(tmp_path, credit=LONG_CREDIT)
    assert len(seen) == 2 and all(s.endswith(" · CC BY-SA 4.0") for s in seen)


def test_pillow_pixel_limit_matches_the_api():
    assert cover.MAX_COVER_PIXELS == 40_000_000 and Image.MAX_IMAGE_PIXELS == cover.MAX_COVER_PIXELS


def _gif(path):
    Image.new("RGB", (40, 30), RED).save(path, "GIF")


def _bmp(path):
    Image.new("RGB", (40, 30), RED).save(path, "BMP")


def _truncated_jpeg(path):
    Image.new("RGB", (400, 300), RED).save(path, "JPEG")
    path.write_bytes(path.read_bytes()[:200])


@pytest.mark.parametrize("make", [_gif, _bmp, _truncated_jpeg])
def test_only_whole_jpeg_or_png_images_are_decoded(tmp_path, make):
    src = tmp_path / "src.img"
    make(src)
    with pytest.raises(StageError) as err:
        frame(tmp_path, image=src)
    assert err.value.code == "encode_failed"


def test_images_over_the_pixel_limit_are_refused(tmp_path, monkeypatch):
    monkeypatch.setattr(cover, "MAX_COVER_PIXELS", 100)
    with pytest.raises(StageError) as err:
        frame(tmp_path, image=write_image(tmp_path / "big.png", size=(20, 20)))
    assert err.value.code == "encode_failed"


@pytest.mark.parametrize("exc", [struct.error("bad"), MemoryError(), Image.DecompressionBombError("bomb")])
def test_decoder_crashes_are_encode_failed(tmp_path, monkeypatch, exc):
    src = write_image(tmp_path / "src.png")

    def boom(*a, **k):
        raise exc
    monkeypatch.setattr(cover.Image, "open", boom)
    with pytest.raises(StageError) as err:
        frame(tmp_path, image=src)
    assert err.value.code == "encode_failed"


BG = np.asarray((0x2b, 0x10, 0x55), dtype=np.float64)


def frame_centre(path: Path) -> np.ndarray:
    return region(path, (540, 260, 740, 460)).mean(axis=(0, 1))


def test_frame_dims_the_image_with_the_theme_background(tmp_path):
    out = frame(tmp_path, image=write_image(tmp_path / "solid.png", color=(200, 180, 20)))
    expected = 0.45 * np.asarray((200, 180, 20)) + 0.55 * BG
    assert np.abs(frame_centre(out) - expected).max() <= 2


def test_sixteen_bit_greyscale_is_scaled_to_eight_bit(tmp_path):
    src = tmp_path / "grey16.png"
    Image.fromarray(np.full((300, 400), 32896, dtype=np.uint16)).save(src)  # 32896 / 257 = 128
    assert Image.open(src).mode.startswith("I")
    out = frame(tmp_path, image=src)
    expected = 0.45 * 128 + 0.55 * BG
    assert np.abs(frame_centre(out) - expected).max() <= 2


def _rgba(path):
    Image.new("RGBA", (400, 300), (255, 255, 255, 0)).save(path)


def _la(path):
    Image.new("LA", (400, 300), (255, 0)).save(path)


def _palette(path):
    img = Image.new("P", (400, 300), 1)
    img.putpalette([0, 0, 0, 255, 255, 255] + [0] * 762)
    img.save(path, transparency=1)


@pytest.mark.parametrize("make", [_rgba, _la, _palette])
def test_transparency_is_flattened_onto_the_theme_background(tmp_path, make):
    src = tmp_path / "clear.png"
    make(src)
    out = frame(tmp_path, image=src)
    assert np.abs(frame_centre(out) - BG).max() <= 2


def test_exif_orientation_is_applied(tmp_path):
    img = Image.new("RGB", (600, 300), (0, 0, 255))
    img.paste((255, 0, 0), (0, 0, 300, 300))  # left half red, right half blue
    exif = Image.Exif()
    exif[0x0112] = 6  # rotate 90 degrees clockwise to display: left becomes top
    src = tmp_path / "rotated.jpg"
    img.save(src, "JPEG", exif=exif.tobytes())
    out = Image.open(frame(tmp_path, image=src)).convert("RGB")
    top, bottom = out.getpixel((640, 30)), out.getpixel((640, 690))
    assert top[0] > top[2] and bottom[2] > bottom[0]
