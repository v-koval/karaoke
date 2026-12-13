"""Generated default package cover.

A production without an uploaded cover gets a 720x720 JPEG drawn here (see
docs/superpowers/specs/2026-12-09-generated-cover-design.md): a diagonal
gradient from the theme background to the same colour with its hue rotated by
40 degrees, a ring of 96 rays whose lengths follow the loudness (RMS) of the
final mix over the whole song, and the title and artist in DejaVu Sans. The
same inputs always give the same bytes: no randomness, no clock.

A found background image (docs/superpowers/specs/2026-12-13-background-image-search-design.md)
can instead be drawn as an overlay cover: the image cover-cropped under a
diagonal scrim of the theme background, with the same wave and title block and
the image credit; ``frame_background`` makes the blurred, dimmed 1280x720
video background from the same image.
"""
from __future__ import annotations

import colorsys
import math
import re
import struct
import wave
from pathlib import Path
from typing import Any, Mapping

import numpy as np
from PIL import Image, ImageDraw, ImageFilter, ImageFont, ImageOps

from .adapters.base import StageError

SIZE = 720
HUE_SHIFT = 40.0
RAYS = 96
MIN_RAY, RAY_RANGE = 8.0, 112.0
_CHUNK_FRAMES = 1 << 16
FONT_REGULAR, FONT_BOLD = "DejaVuSans.ttf", "DejaVuSans-Bold.ttf"
SCALE = 2  # drawn at 1440x1440 and downsampled: smooth rays and edges
WAVE_CENTER = (504, 196)
INNER_RADIUS, HUB_RADIUS, RAY_WIDTH = 56, 40, 6
TEXT_LEFT, TEXT_WIDTH, TEXT_BOTTOM = 48, 624, 672
TITLE_MAX_SIZE, TITLE_MIN_SIZE, TITLE_STEP, TITLE_MAX_LINES = 64, 36, 4, 3
ARTIST_SIZE, ARTIST_ALPHA = 32, 179  # 70 % opacity
LINE_SPACING = 1.15
JPEG_QUALITY = 92
ELLIPSIS = "…"
CREDIT_SIZE = 14          # cover, px at 1x
FRAME_CREDIT_SIZE = 16    # frame, px
CREDIT_ALPHA = 179        # 70 % opacity
CREDIT_RIGHT, CREDIT_BOTTOM = 12, 10  # cover: baseline at (SIZE - 12, SIZE - 10)
FRAME_MARGIN = 12
SCRIM_TOP_RIGHT, SCRIM_BOTTOM_LEFT = 0.25, 0.80
FRAME_BLUR_RADIUS, FRAME_DIM = 24, 0.55
FRAME_SIZE = (1280, 720)
SHADOW_ALPHA, SHADOW_BLUR_RADIUS = 0.85, 4  # overlay cover: blur radius in px at 1x
DISC_ALPHA = 0.65  # overlay cover: soft disc of the theme background behind the wave
DISC_INNER_RADIUS = INNER_RADIUS + MIN_RAY + RAY_RANGE  # 176: the longest possible ray
DISC_OUTER_RADIUS = 216  # the disc fades linearly to 0 between the two radii (px at 1x)
CREDIT_SEPARATOR = " · "  # "<author> · <licence>": only the author part is ellipsized
IMAGE_FORMATS = ("JPEG", "PNG")  # the formats the API stores for covers
# Same bound as the API's MaxCoverPixels (internal/productions/cover.go): Pillow
# refuses larger images, and _open_fitted checks it before decoding.
MAX_COVER_PIXELS = 40_000_000
Image.MAX_IMAGE_PIXELS = MAX_COVER_PIXELS
_COLOR = re.compile(r"^#[0-9A-Fa-f]{6}$")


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
    except (wave.Error, EOFError, OSError, ValueError) as exc:  # ValueError: cut mid-sample
        raise _wave_failed(f"cannot read the mix ({exc})") from None
    if pos < total:
        raise _wave_failed(f"the mix is truncated ({pos} of {total} frames)")
    rms = np.sqrt(sums / np.maximum(counts, 1))
    peak = float(rms.max())
    norm = rms / peak if peak > 0 else np.zeros(count)
    return [MIN_RAY + RAY_RANGE * float(v) for v in norm]


def _font_path(font_dir: Path, name: str) -> Path:
    path = Path(font_dir) / name
    if not path.is_file():
        raise StageError("encode_failed", f"Cover font not found: {path}", False)
    return path


def _load(path: Path, size: int, scale: int = SCALE) -> ImageFont.FreeTypeFont:
    # FreeTypeFont opens exactly this file; ImageFont.truetype would fall back
    # to same-named fonts in system folders, a hidden substitute.
    try:
        return ImageFont.FreeTypeFont(str(path), size * scale)
    except OSError as exc:
        raise StageError("encode_failed", f"Cover font cannot be loaded: {path} ({exc})", False) from None


def _fit(text: str, font: ImageFont.FreeTypeFont, width: float, suffix: str = "") -> int:
    """The longest prefix length k (at least 1) with text[:k] + suffix within width (binary search)."""
    lo, hi = 1, len(text)
    while lo < hi:
        mid = (lo + hi + 1) // 2
        if font.getlength(text[:mid].rstrip() + suffix) <= width:
            lo = mid
        else:
            hi = mid - 1
    return lo


def _wrap(text: str, font: ImageFont.FreeTypeFont, width: float, max_lines: int) -> tuple[list[str], bool]:
    """Greedy wrap on spaces; a word wider than the box breaks by characters.

    Stops after max_lines lines: returns them and whether text was left over.
    """
    lines: list[str] = []
    cur = ""
    words = text.split()
    for i, word in enumerate(words):
        cand = f"{cur} {word}" if cur else word
        if font.getlength(cand) <= width:
            cur = cand
            continue
        if cur:
            lines.append(cur)
            cur = ""
        while font.getlength(word) > width and len(lines) < max_lines:
            k = _fit(word, font, width)
            lines.append(word[:k])
            word = word[k:]
        if len(lines) >= max_lines:
            return lines[:max_lines], True
        cur = word
    if cur:
        lines.append(cur)
    return lines[:max_lines], len(lines) > max_lines


def _ellipsize(text: str, font: ImageFont.FreeTypeFont, width: float, force: bool = False) -> str:
    if not force and font.getlength(text) <= width:
        return text
    return text[: _fit(text, font, width, ELLIPSIS)].rstrip() + ELLIPSIS


def title_layout(title: str, bold: Path) -> tuple[int, list[str]]:
    """The largest size (64 down to 36 by 4) at which the title wraps to at most
    3 lines; at 36 px the third line ends with an ellipsis."""
    width = TEXT_WIDTH * SCALE
    size, lines = TITLE_MAX_SIZE, []
    for size in range(TITLE_MAX_SIZE, TITLE_MIN_SIZE - 1, -TITLE_STEP):
        lines, overflow = _wrap(title, _load(bold, size), width, TITLE_MAX_LINES)
        if not overflow:
            return size, lines
    font = _load(bold, size)
    return size, lines[:-1] + [_ellipsize(lines[-1], font, width, force=True)]


def _gradient(start: tuple[int, int, int], end: tuple[int, int, int], size: int) -> Image.Image:
    t = (np.arange(size, dtype=np.float32)[:, None] + np.arange(size, dtype=np.float32)[None, :]) / (2 * (size - 1))
    arr = np.empty((size, size, 3), dtype=np.float32)
    for c in range(3):
        arr[..., c] = start[c] + (end[c] - start[c]) * t
    return Image.fromarray(np.rint(arr).astype(np.uint8), "RGB").convert("RGBA")


def _draw_wave(draw: ImageDraw.ImageDraw, lengths: list[float], color: tuple[int, int, int]) -> None:
    cx, cy = WAVE_CENTER[0] * SCALE, WAVE_CENTER[1] * SCALE
    width, r0, half = RAY_WIDTH * SCALE, INNER_RADIUS * SCALE, RAY_WIDTH * SCALE / 2
    for i, length in enumerate(lengths):
        a = -math.pi / 2 + 2 * math.pi * i / len(lengths)  # 12 o'clock, clockwise (y grows down)
        r1 = r0 + length * SCALE
        ends = [(cx + r0 * math.cos(a), cy + r0 * math.sin(a)), (cx + r1 * math.cos(a), cy + r1 * math.sin(a))]
        draw.line(ends, fill=color, width=width)
        for x, y in ends:  # round caps
            draw.ellipse([x - half, y - half, x + half, y + half], fill=color)
    hub = HUB_RADIUS * SCALE
    draw.ellipse([cx - hub, cy - hub, cx + hub, cy + hub], fill=color)


def _checked_colours(visualizer: Mapping[str, Any]) -> None:
    for key in ("background", "foreground"):
        value = visualizer.get(key)
        if not (isinstance(value, str) and _COLOR.match(value)):
            raise StageError("invalid_input", f"Cover {key} colour must be #RRGGBB", False)


def _checked_title(title: Any) -> str:
    title = title.strip() if isinstance(title, str) else ""
    if not title:
        raise StageError("invalid_input", "Cover title is empty", False)
    return title


def _draw_wave_and_title(img: Image.Image, lengths: list[float], fg: tuple[int, int, int], title: str,
                         artist: str | None, bold: Path, regular: Path) -> Image.Image:
    """The ring of rays and the title/artist block, shared by both cover styles (RGBA, drawn at SCALE)."""
    draw = ImageDraw.Draw(img)
    _draw_wave(draw, lengths, fg)
    size, lines = title_layout(title, bold)
    font = _load(bold, size)
    line_h = round(size * SCALE * LINE_SPACING)
    artist = (artist or "").strip()
    artist_h = round(ARTIST_SIZE * SCALE * LINE_SPACING) if artist else 0
    x = TEXT_LEFT * SCALE
    y = TEXT_BOTTOM * SCALE - artist_h - line_h * len(lines)
    for line in lines:
        draw.text((x, y), line, font=font, fill=fg, anchor="la")
        y += line_h
    if artist:
        artist_font = _load(regular, ARTIST_SIZE)
        layer = Image.new("RGBA", img.size, (0, 0, 0, 0))
        ImageDraw.Draw(layer).text((x, y), _ellipsize(artist, artist_font, TEXT_WIDTH * SCALE),
                                   font=artist_font, fill=fg + (ARTIST_ALPHA,), anchor="la")
        img = Image.alpha_composite(img, layer)
    return img


def _shadow(size: tuple[int, int], lengths: list[float], color: tuple[int, int, int], title: str,
            artist: str | None, bold: Path, regular: Path) -> Image.Image:
    """The wave and title block (the same shared layout) in `color` at SHADOW_ALPHA, blurred: an RGBA layer.

    The colour is constant over the whole layer, so the blur only spreads the alpha.
    """
    shapes = _draw_wave_and_title(Image.new("RGBA", size, color + (0,)), lengths, color, title, artist, bold, regular)
    alpha = shapes.getchannel("A").point(lambda v: round(v * SHADOW_ALPHA))
    alpha = alpha.filter(ImageFilter.GaussianBlur(SHADOW_BLUR_RADIUS * SCALE))
    layer = Image.new("RGBA", size, color + (0,))
    layer.putalpha(alpha)
    return layer


def _fit_credit(credit: str, font: ImageFont.FreeTypeFont, width: float) -> str:
    """The credit within width: only the author (before the last " · ") is ellipsized and
    " · <licence>" stays whole; when even the licence does not fit, the whole text is ellipsized."""
    if font.getlength(credit) <= width:
        return credit
    author, sep, licence = credit.rpartition(CREDIT_SEPARATOR)
    suffix = ELLIPSIS + sep + licence
    if sep and author and font.getlength(author[:1] + suffix) <= width:
        return author[: _fit(author, font, width, suffix)].rstrip() + suffix
    return _ellipsize(credit, font, width, force=True)


def _draw_credit(img: Image.Image, credit: str, font: ImageFont.FreeTypeFont, fg: tuple[int, int, int],
                 right: float, baseline: float) -> Image.Image:
    """The credit right-aligned on the baseline, at most half the image width, at 70 % opacity."""
    layer = Image.new("RGBA", img.size, (0, 0, 0, 0))
    ImageDraw.Draw(layer).text((right, baseline), _fit_credit(credit, font, img.size[0] / 2),
                               font=font, fill=fg + (CREDIT_ALPHA,), anchor="rs")
    return Image.alpha_composite(img, layer)


def _flatten(img: Image.Image, background: tuple[int, int, int]) -> Image.Image:
    """RGB: 16-bit greyscale scaled to 8 bit, transparency laid over the theme background."""
    if img.mode == "I" or img.mode.startswith("I;16"):
        wide = np.asarray(img).astype(np.float64)
        img = Image.fromarray(np.rint(np.clip(wide, 0, 65535) / 257).astype(np.uint8), "L")
    if img.mode in ("RGBA", "LA", "PA", "RGBa", "La") or "transparency" in img.info:
        base = Image.new("RGBA", img.size, background + (255,))
        return Image.alpha_composite(base, img.convert("RGBA")).convert("RGB")
    return img.convert("RGB")


def _open_fitted(image: Path, size: tuple[int, int], background: tuple[int, int, int]) -> Image.Image:
    """The JPEG or PNG image upright, in RGB, scaled to cover size and centre-cropped (LANCZOS)."""
    try:
        with Image.open(image, formats=IMAGE_FORMATS) as src:
            if src.width * src.height > MAX_COVER_PIXELS:
                raise ValueError("too many pixels")
            upright = _flatten(ImageOps.exif_transpose(src), background)
        return ImageOps.fit(upright, size, Image.Resampling.LANCZOS, centering=(0.5, 0.5))
    except (OSError, ValueError, SyntaxError, struct.error, MemoryError, Image.DecompressionBombError):
        raise StageError("encode_failed", "Cover image cannot be read", False) from None


def _blend(img: Image.Image, color: tuple[int, int, int], alpha: np.ndarray | float) -> Image.Image:
    """color laid over img with the given alpha (a scalar or an HxW array), as RGBA."""
    arr = np.asarray(img.convert("RGB"), dtype=np.float32)
    a = np.asarray(alpha, dtype=np.float32)
    if a.ndim == 2:
        a = a[..., None]
    out = arr * (1 - a) + np.asarray(color, dtype=np.float32) * a
    return Image.fromarray(np.rint(out).astype(np.uint8), "RGB").convert("RGBA")


def _scrim_alpha(size: int) -> np.ndarray:
    """Linear alpha from SCRIM_TOP_RIGHT at the top-right corner to SCRIM_BOTTOM_LEFT at the bottom-left."""
    idx = np.arange(size, dtype=np.float32)
    t = ((size - 1 - idx)[None, :] + idx[:, None]) / (2 * (size - 1))
    return SCRIM_TOP_RIGHT + (SCRIM_BOTTOM_LEFT - SCRIM_TOP_RIGHT) * t


def _disc_alpha(size: int) -> np.ndarray:
    """DISC_ALPHA within DISC_INNER_RADIUS of the wave centre, fading linearly to 0 at DISC_OUTER_RADIUS."""
    idx = np.arange(size, dtype=np.float32) + 0.5  # pixel centres, at SCALE
    dx = idx[None, :] - WAVE_CENTER[0] * SCALE
    dy = idx[:, None] - WAVE_CENTER[1] * SCALE
    r = np.sqrt(dx * dx + dy * dy) / SCALE
    fade = np.clip((DISC_OUTER_RADIUS - r) / (DISC_OUTER_RADIUS - DISC_INNER_RADIUS), 0.0, 1.0)
    return DISC_ALPHA * fade


def _save_cover(img: Image.Image, out: Path) -> Path:
    img.resize((SIZE, SIZE), Image.Resampling.LANCZOS).convert("RGB").save(out, "JPEG", quality=JPEG_QUALITY)
    return out


def render_cover(wav: Path, out: Path, *, visualizer: Mapping[str, Any], title: str, artist: str | None,
                 font_dir: Path) -> Path:
    """Draws the default cover for a package without an uploaded one."""
    title = _checked_title(title)
    _checked_colours(visualizer)
    bold, regular = _font_path(font_dir, FONT_BOLD), _font_path(font_dir, FONT_REGULAR)
    lengths = ray_lengths(wav)
    fg = _rgb(visualizer["foreground"])
    img = _gradient(_rgb(visualizer["background"]), _rgb(rotate_hue(visualizer["background"])), SIZE * SCALE)
    img = _draw_wave_and_title(img, lengths, fg, title, artist, bold, regular)
    return _save_cover(img, out)


def render_overlay_cover(image: Path, wav: Path, out: Path, *, visualizer: Mapping[str, Any], title: str,
                         artist: str | None, credit: str, font_dir: Path) -> Path:
    """Draws the cover over a found image: scrim, shadow, wave, title block and credit."""
    title = _checked_title(title)
    _checked_colours(visualizer)
    bold, regular = _font_path(font_dir, FONT_BOLD), _font_path(font_dir, FONT_REGULAR)
    bg, fg = _rgb(visualizer["background"]), _rgb(visualizer["foreground"])
    fitted = _open_fitted(image, (SIZE * SCALE, SIZE * SCALE), bg)
    lengths = ray_lengths(wav)
    img = _blend(fitted, bg, _scrim_alpha(SIZE * SCALE))
    img = _blend(img, bg, _disc_alpha(SIZE * SCALE))
    img = Image.alpha_composite(img, _shadow(img.size, lengths, bg, title, artist, bold, regular))
    img = _draw_wave_and_title(img, lengths, fg, title, artist, bold, regular)
    credit = credit.strip() if isinstance(credit, str) else ""
    if credit:
        img = _draw_credit(img, credit, _load(regular, CREDIT_SIZE), fg,
                           (SIZE - CREDIT_RIGHT) * SCALE, (SIZE - CREDIT_BOTTOM) * SCALE)
    return _save_cover(img, out)


def frame_background(image: Path, out: Path, *, visualizer: Mapping[str, Any], credit: str,
                     font_dir: Path) -> Path:
    """The 1280x720 video background: the found image blurred, dimmed by the theme background, credited."""
    _checked_colours(visualizer)
    credit = credit.strip() if isinstance(credit, str) else ""
    font = _load(_font_path(font_dir, FONT_REGULAR), FRAME_CREDIT_SIZE, scale=1) if credit else None
    bg = _rgb(visualizer["background"])
    fitted = _open_fitted(image, FRAME_SIZE, bg).filter(ImageFilter.GaussianBlur(FRAME_BLUR_RADIUS))
    img = _blend(fitted, bg, FRAME_DIM)
    if font is not None:
        img = _draw_credit(img, credit, font, _rgb(visualizer["foreground"]),
                           FRAME_SIZE[0] - FRAME_MARGIN, FRAME_SIZE[1] - FRAME_MARGIN)
    img.convert("RGB").save(out, "PNG")
    return out
