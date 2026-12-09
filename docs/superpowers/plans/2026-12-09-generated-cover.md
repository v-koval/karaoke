# Generated Default Cover Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace the worker's frame-and-block placeholder cover with a generated
720×720 cover. It has a gradient from the theme colours, a circular wave from
the song's loudness, and the title and artist. The editor preview shows an
approximation.

**Architecture:**

- A new pure-Python module `worker/karaoke_worker/cover.py` draws the cover.
  It uses Pillow and numpy and reads the final mixed WAV with the stdlib `wave`
  module.
- `render._cover` calls it when the job has no uploaded cover asset. The FFmpeg
  `cover_command` is removed.
- The API's default `RENDERER_VERSION` becomes `karaoke-render-2`, so unchanged
  revisions re-render.
- The web `VisualizerSettings` preview draws a CSS gradient. Its hue-rotation
  helper mirrors the worker's.

**Tech Stack:**

- Worker: Python 3.11, Pillow 13 (already in `worker/uv.lock` as a transitive
  dependency), numpy, pytest.
- API: Go.
- Web: React 19 / TypeScript with Vitest and Testing Library (Node 22 Docker
  only).
- Fonts: Debian `fonts-dejavu-core`.

Spec: `docs/superpowers/specs/2026-12-09-generated-cover-design.md`.

**Spec adjustments made by this plan (Task 1 updates the spec text):**

- Pillow becomes a base worker dependency, not a `media` extra dependency. The
  CI `python` job installs only `--extra dev`, and `render.py` (imported by
  those tests) imports the cover module.
- Pillow 13.0.0 is already locked, so no new package is downloaded.
- The wave centre moves to (504, 196). The longest ray then ends at y = 372,
  above the text area that starts at y = 380.

**Commands:**

- Worker tests, host (Windows venv; font tests skip):
  ```
  uv run --locked --directory worker pytest -m "not slow" -q
  ```
- Worker cover tests with fonts (Docker, Debian bookworm like the worker image):
  ```
  MSYS_NO_PATHCONV=1 docker run --rm -v "/d/Project/Karaoke/worker:/src:ro" python:3.11-slim-bookworm@sha256:ef56ae98435cc40d8a27020b0b32a9941515acd5840f0fba34858bb34dd362d1 sh -c "apt-get update -qq && apt-get install -y -qq fonts-dejavu-core >/dev/null && pip install -q uv==0.8.22 && mkdir /w && cp -r /src/pyproject.toml /src/uv.lock /src/karaoke_worker /src/tests /w/ && cd /w && uv sync -q --locked --extra dev && uv run --locked pytest -q tests/test_cover.py"
  ```
- Go:
  ```
  go test ./internal/config/ ./internal/packages/
  ```
- Web (Node 22 Docker only; never host Node 24):
  ```
  MSYS_NO_PATHCONV=1 docker run --rm -v "/d/Project/Karaoke/web:/src" -w /src node:22-bookworm-slim@sha256:be979e5523c76fa4d5ca4ebd3099078f220aa47ec39c48ad5b5df9314debd6eb sh -c "npm test -- --pool=vmThreads --maxWorkers=2 && npm run build"
  ```

Commits end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.

---

## File structure

| File | Responsibility |
|---|---|
| `worker/karaoke_worker/cover.py` (new) | `rotate_hue`, `ray_lengths`, `render_cover`: everything about drawing the default cover |
| `worker/tests/test_cover.py` (new) | Unit tests of the module (font-dependent ones skip without DejaVu) |
| `worker/karaoke_worker/pipeline.py` | `Settings.cover_font_dir` (`COVER_FONT_DIR`) |
| `worker/karaoke_worker/render.py` | `_cover` uses `cover.render_cover` for jobs without a cover asset |
| `worker/karaoke_worker/adapters/video.py` | Remove `cover_command` |
| `worker/pyproject.toml`, `worker/uv.lock` | Pillow as a direct base dependency |
| `deploy/worker.Dockerfile`, `.github/workflows/ci.yml` | Install `fonts-dejavu-core` |
| `internal/config/config.go`, `internal/packages/service.go`, `deploy/docker-compose.yml`, `.env.example`, `README.md` | Default `karaoke-render-2` |
| `web/src/editor/coverColors.ts` (new) | `rotateHue` mirror of the worker |
| `web/src/editor/VisualizerSettings.tsx`, `editor.css`, `EditorPage.tsx` | Generated-cover preview with artist |
| `docs/package-format.md`, `docs/operations.md`, `docs/model-licenses.md` | Docs |

---

### Task 1: Pillow dependency, font setting, spec adjustments

**Files:**
- Modify: `worker/pyproject.toml` (`dependencies`)
- Modify: `worker/uv.lock` (via `uv lock`)
- Modify: `worker/karaoke_worker/pipeline.py:85-150` (`Settings`)
- Modify: `docs/superpowers/specs/2026-12-09-generated-cover-design.md`
- Test: `worker/tests/test_render_pipeline.py` (near the existing `Settings` tests at the end)

- [ ] **Step 1: Write the failing test** (append to `worker/tests/test_render_pipeline.py`)

```python
def test_cover_font_dir_setting():
    assert Settings().cover_font_dir == Path("/usr/share/fonts/truetype/dejavu")
    assert Settings.from_env({"COVER_FONT_DIR": "/opt/fonts"}).cover_font_dir == Path("/opt/fonts")
    assert Settings.from_env({"COVER_FONT_DIR": ""}).cover_font_dir == Path("/usr/share/fonts/truetype/dejavu")
```

- [ ] **Step 2: Run it.** Run `uv run --locked --directory worker pytest -q tests/test_render_pipeline.py -k cover_font_dir`. Expected: FAIL with `AttributeError: ... 'cover_font_dir'`.

- [ ] **Step 3: Implement.** In `Settings`, after `workspace_root`:

```python
    cover_font_dir: Path = Path("/usr/share/fonts/truetype/dejavu")  # DejaVu Sans (fonts-dejavu-core)
```

In `from_env`, before `return cls(`:

```python
        cover_font_dir = env.get("COVER_FONT_DIR")
```

and add the argument:

```python
            cover_font_dir=Path(cover_font_dir) if cover_font_dir else cls.cover_font_dir,
```

In `worker/pyproject.toml` `dependencies`, add after `"numpy>=1.26,<3",`:

```toml
  "pillow>=13,<14",
```

Then run `uv lock --directory worker`. Expected: the lock keeps `pillow 13.0.0` and only adds it to the `karaoke-worker` dependency lists. Check with `git diff --stat worker/uv.lock`: a few lines, and no new `[[package]]`.

In the spec:

- change «Pillow (HPND licence) is added to the worker's `media` extra and pinned in `worker/uv.lock`. Locking downloads it from PyPI once.» to «Pillow (HPND licence) becomes a direct base dependency of the worker (`render.py` imports the cover module in the dev-only CI job). Pillow 13.0.0 was already pinned in `worker/uv.lock` as a transitive dependency, so nothing new is downloaded.»;
- in "Scope", change «Pillow is added to the worker dependencies» if it says `media`;
- change the wave centre `(504, 216)` to `(504, 196)`, adding «so the longest ray (radius 176) ends at y = 372, above the text area».

- [ ] **Step 4: Run.** Run `uv run --locked --directory worker pytest -q tests/test_render_pipeline.py -k cover_font_dir`. Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add worker/pyproject.toml worker/uv.lock worker/karaoke_worker/pipeline.py worker/tests/test_render_pipeline.py docs/superpowers/specs/2026-12-09-generated-cover-design.md
git commit -m "feat(worker): pillow dependency and COVER_FONT_DIR setting for generated covers"
```

---

### Task 2: `rotate_hue` and `ray_lengths`

**Files:**
- Create: `worker/karaoke_worker/cover.py`
- Create: `worker/tests/test_cover.py`

- [ ] **Step 1: Write the failing tests** (`worker/tests/test_cover.py`)

```python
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
    assert lengths[-1] == pytest.approx(cover.MIN_RAY + cover.RAY_RANGE)
    assert lengths[10] < lengths[50] < lengths[90]
    assert all(cover.MIN_RAY <= v <= cover.MIN_RAY + cover.RAY_RANGE for v in lengths)


def test_ray_lengths_of_silence_are_an_even_ring(tmp_path):
    lengths = cover.ray_lengths(write_wav(tmp_path / "s.wav", np.zeros(44100)))
    assert lengths == [cover.MIN_RAY] * 96


def test_ray_lengths_of_a_mix_shorter_than_the_ray_count(tmp_path):
    lengths = cover.ray_lengths(write_wav(tmp_path / "t.wav", np.full(10, 1000)))
    assert len(lengths) == 96 and max(lengths) == cover.MIN_RAY + cover.RAY_RANGE


@pytest.mark.parametrize("make", [
    lambda p: write_wav(p, np.zeros(0)),
    lambda p: p.write_bytes(b"RIFF not a wave") and p,
])
def test_ray_lengths_refuse_unreadable_or_empty_mix(tmp_path, make):
    path = tmp_path / "bad.wav"
    make(path)
    with pytest.raises(StageError) as err:
        cover.ray_lengths(path)
    assert err.value.code == "encode_failed"
```

- [ ] **Step 2: Run.** Run `uv run --locked --directory worker pytest -q tests/test_cover.py`. Expected: FAIL, `ImportError: cannot import name 'cover'`.

- [ ] **Step 3: Implement** `worker/karaoke_worker/cover.py`:

```python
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
import math
import wave
from pathlib import Path
from typing import Any, Mapping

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

    Streams the file in chunks, so a long song is never held in memory twice.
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
```

- [ ] **Step 4: Run.** Run `uv run --locked --directory worker pytest -q tests/test_cover.py`. Expected: all PASS.

- [ ] **Step 5: Commit**

```bash
git add worker/karaoke_worker/cover.py worker/tests/test_cover.py
git commit -m "feat(worker): cover hue rotation and loudness rays from the mix"
```

---

### Task 3: `render_cover` (gradient, wave, title and artist)

**Files:**
- Modify: `worker/karaoke_worker/cover.py`
- Modify: `worker/tests/test_cover.py`

- [ ] **Step 1: Write the failing tests** (append to `worker/tests/test_cover.py`)

```python
from PIL import Image  # noqa: E402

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
def test_title_layout_shrinks_then_ellipsizes(tmp_path):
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
```

(Check `StageError`'s message attribute name in `worker/karaoke_worker/adapters/base.py` and use it; the plan assumes `.message`.)

- [ ] **Step 2: Run.** Run `uv run --locked --directory worker pytest -q tests/test_cover.py`. Expected: the two no-font tests FAIL with `AttributeError: ... 'render_cover'`; the `needs_font` tests SKIP on Windows.

- [ ] **Step 3: Implement.** Add to the `cover.py` imports:

```python
from PIL import Image, ImageDraw, ImageFont
```

Add after the existing constants:

```python
SCALE = 2  # drawn at 1440x1440 and downsampled: smooth rays without per-shape anti-aliasing
WAVE_CENTER = (504, 196)
INNER_RADIUS, HUB_RADIUS, RAY_WIDTH = 56, 40, 6
TEXT_LEFT, TEXT_WIDTH, TEXT_BOTTOM = 48, 624, 672
TITLE_MAX_SIZE, TITLE_MIN_SIZE, TITLE_STEP, TITLE_MAX_LINES = 64, 36, 4, 3
ARTIST_SIZE, ARTIST_ALPHA = 32, 179  # 70 % opacity
LINE_SPACING = 1.15
JPEG_QUALITY = 92
ELLIPSIS = "…"
```

and the drawing code at the end of the module:

```python
def _font_path(font_dir: Path, name: str) -> Path:
    path = Path(font_dir) / name
    if not path.is_file():
        raise StageError("encode_failed", f"Cover font not found: {path}", False)
    return path


def _load(path: Path, size: int) -> ImageFont.FreeTypeFont:
    try:
        return ImageFont.truetype(str(path), size * SCALE)
    except OSError as exc:
        raise StageError("encode_failed", f"Cover font not found: {path} ({exc})", False) from None


def _wrap(text: str, font: ImageFont.FreeTypeFont, width: float) -> list[str]:
    """Greedy wrap on spaces; a word wider than the box breaks by characters."""
    lines: list[str] = []
    cur = ""
    for word in text.split():
        cand = f"{cur} {word}" if cur else word
        if font.getlength(cand) <= width:
            cur = cand
            continue
        if cur:
            lines.append(cur)
            cur = ""
        while font.getlength(word) > width:
            k = len(word) - 1
            while k > 1 and font.getlength(word[:k]) > width:
                k -= 1
            lines.append(word[:k])
            word = word[k:]
        cur = word
    if cur:
        lines.append(cur)
    return lines


def _ellipsize(text: str, font: ImageFont.FreeTypeFont, width: float) -> str:
    if font.getlength(text) <= width:
        return text
    while text and font.getlength(text.rstrip() + ELLIPSIS) > width:
        text = text[:-1]
    return text.rstrip() + ELLIPSIS


def title_layout(title: str, bold: Path) -> tuple[int, list[str]]:
    """The largest size (64 down to 36 by 4) at which the title wraps to at most
    3 lines; at 36 px the third line ends with an ellipsis."""
    width = TEXT_WIDTH * SCALE
    size, lines = TITLE_MAX_SIZE, []
    for size in range(TITLE_MAX_SIZE, TITLE_MIN_SIZE - 1, -TITLE_STEP):
        lines = _wrap(title, _load(bold, size), width)
        if len(lines) <= TITLE_MAX_LINES:
            return size, lines
    font = _load(bold, size)
    rest = " ".join(lines[TITLE_MAX_LINES - 1:])
    return size, lines[: TITLE_MAX_LINES - 1] + [_ellipsize(rest + ELLIPSIS, font, width)]


def _gradient(start: tuple[int, int, int], end: tuple[int, int, int], size: int) -> Image.Image:
    t = (np.arange(size)[:, None] + np.arange(size)[None, :]) / (2 * (size - 1))
    arr = np.empty((size, size, 3))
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


def render_cover(wav: Path, out: Path, *, visualizer: Mapping[str, Any], title: str, artist: str | None,
                 font_dir: Path) -> Path:
    """Draws the default cover for a package without an uploaded one."""
    title = title.strip() if isinstance(title, str) else ""
    if not title:
        raise StageError("invalid_input", "Cover title is empty", False)
    bold, regular = _font_path(font_dir, FONT_BOLD), _font_path(font_dir, FONT_REGULAR)
    lengths = ray_lengths(wav)
    fg = _rgb(visualizer["foreground"])
    img = _gradient(_rgb(visualizer["background"]), _rgb(rotate_hue(visualizer["background"])), SIZE * SCALE)
    draw = ImageDraw.Draw(img)
    _draw_wave(draw, lengths, fg)

    size, lines = title_layout(title, bold)
    font = _load(bold, size)
    line_h = round(size * SCALE * LINE_SPACING)
    artist = (artist or "").strip()
    artist_font = _load(regular, ARTIST_SIZE)
    artist_h = round(ARTIST_SIZE * SCALE * LINE_SPACING) if artist else 0
    x = TEXT_LEFT * SCALE
    y = TEXT_BOTTOM * SCALE - artist_h - line_h * len(lines)
    for line in lines:
        draw.text((x, y), line, font=font, fill=fg, anchor="la")
        y += line_h
    if artist:
        layer = Image.new("RGBA", img.size, (0, 0, 0, 0))
        ImageDraw.Draw(layer).text((x, y), _ellipsize(artist, artist_font, TEXT_WIDTH * SCALE),
                                   font=artist_font, fill=fg + (ARTIST_ALPHA,), anchor="la")
        img = Image.alpha_composite(img, layer)

    img.resize((SIZE, SIZE), Image.Resampling.LANCZOS).convert("RGB").save(out, "JPEG", quality=JPEG_QUALITY)
    return out
```

- [ ] **Step 4: Run on the host.** Run `uv run --locked --directory worker pytest -q tests/test_cover.py`. Expected: PASS, with the `needs_font` tests SKIPPED.

  **Then with fonts:** run the Docker cover-test command from the header. Expected: all `tests/test_cover.py` tests pass, none skipped. If `test_cover_draws_the_wave_and_cyrillic_text` thresholds are off, inspect the image (save it to the scratchpad and view it) before changing the numbers; the layout must match the spec.

- [ ] **Step 5: Commit**

```bash
git add worker/karaoke_worker/cover.py worker/tests/test_cover.py
git commit -m "feat(worker): draw the generated cover with gradient, song wave and title"
```

---

### Task 4: Use the generated cover in the package render

**Files:**
- Modify: `worker/karaoke_worker/render.py:288-302` (`_cover`), `:384` (call)
- Modify: `worker/karaoke_worker/adapters/video.py:133-140` (remove `cover_command`) and its module docstring if it mentions it
- Modify: `worker/tests/test_render_pipeline.py` (`Media`, `media` fixture, new test)
- Modify: `worker/tests/test_video.py:104-108` (remove `test_cover_generated_from_theme`)

- [ ] **Step 1: Write the failing test.** In `Media.__init__` add `self.covers = []`. Add the method:

```python
    def cover(self, wav, out, *, visualizer, title, artist, font_dir):
        self.covers.append({"wav": Path(wav).name, "colors": (visualizer["background"], visualizer["foreground"]),
                            "title": title, "artist": artist, "font_dir": font_dir})
        Path(out).write_bytes(b"generated cover")
        return Path(out)
```

In the `media` fixture add:

```python
    monkeypatch.setattr("karaoke_worker.cover.render_cover", m.cover)
```

New test:

```python
def test_package_without_cover_asset_draws_the_generated_cover_from_the_mix(api, client, settings, media):
    run("render_package", package_job(), client, settings)
    assert media.covers == [{"wav": "accompaniment.wav", "colors": (VIS["background"], VIS["foreground"]),
                             "title": "Песня", "artist": "Артист", "font_dir": settings.cover_font_dir}]
    assert not any(c[-1].endswith("cover.jpg") for c in media.commands)  # no FFmpeg placeholder
    assert api.objects[PREFIX + "cover.jpg"] == b"generated cover"
```

(Use the module's actual visualizer constant name if it is not `VIS`.)

- [ ] **Step 2: Run.** Run `uv run --locked --directory worker pytest -q tests/test_render_pipeline.py`. Expected: the new test FAILS (`media.covers == []`); the others pass.

- [ ] **Step 3: Implement.** In `render.py` imports add:

```python
from . import cover as cover_art
```

Replace `_cover`:

```python
def _cover(r: _Render, visualizer: Mapping[str, Any], dest: Path, wav: Path, production: Mapping[str, Any]) -> Path:
    cover = r.job.input.get("cover")
    if cover is None:
        cover_art.render_cover(wav, dest, visualizer=visualizer, title=production["title"],
                               artist=production.get("artist"), font_dir=r.settings.cover_font_dir)
    else:
        if not (isinstance(cover, Mapping) and isinstance(cover.get("storage_key"), str)
                and cover["storage_key"].startswith(f"productions/{r.job.production_id}/")
                and isinstance(cover.get("sha256"), str) and _HEX64.match(cover["sha256"])):
            raise _invalid("package input has an invalid cover asset")
        image = r.download_verified(cover["storage_key"], cover["sha256"], r.ws / "cover-source", "cover image")
        run_bounded(video.cover_from_image_command(image, dest, visualizer), r.settings.ffmpeg_timeout, r.cancel,
                    failure_code="encode_failed")
    if not dest.is_file() or dest.stat().st_size == 0:
        raise StageError("encode_failed", "No cover image was produced", False)
    return dest
```

and the call in `render_package`:

```python
    cover = _cover(r, visualizer, root / "cover.jpg", wav, production)
```

Update the `render.py` module docstring, if it describes the generated cover, to say «a generated cover (karaoke_worker.cover)». Delete `cover_command` from `adapters/video.py` and `test_cover_generated_from_theme` from `tests/test_video.py`. Search for leftovers with `grep -rn "cover_command" worker`; it must return nothing.

- [ ] **Step 4: Run.** Run `uv run --locked --directory worker pytest -m "not slow" -q`. Expected: all pass (font tests skipped on the host).

- [ ] **Step 5: Commit**

```bash
git add worker/karaoke_worker/render.py worker/karaoke_worker/adapters/video.py worker/tests/test_render_pipeline.py worker/tests/test_video.py
git commit -m "feat(worker): packages without an uploaded cover get the generated cover"
```

---

### Task 5: Fonts in the image and CI; docs

**Files:**
- Modify: `deploy/worker.Dockerfile:14-16`
- Modify: `.github/workflows/ci.yml` (`python` job)
- Modify: `docs/package-format.md:23`, `docs/operations.md`, `docs/model-licenses.md`

- [ ] **Step 1: Dockerfile.** Add `fonts-dejavu-core` to the apt line:

```dockerfile
       ffmpeg fluidsynth espeak-ng libsndfile1 git fonts-dejavu-core \
```

- [ ] **Step 2: CI.** In the `python` job, before `uv sync`, add:

```yaml
      - run: sudo apt-get update -qq && sudo apt-get install -y -qq fonts-dejavu-core
```

- [ ] **Step 3: Docs.**
  - `docs/package-format.md`, the `cover.jpg` row: «Square 720×720 cover: the revision's cover asset letterboxed onto the theme background, or a generated cover — a gradient from the theme background, a ring of rays following the loudness of the accompaniment, and the title and artist (DejaVu Sans).»
  - `docs/operations.md`: add a short "Generated covers" section. It says:
    - the worker draws default covers with Pillow and DejaVu Sans from `fonts-dejavu-core` (in the worker image);
    - `COVER_FONT_DIR` (default `/usr/share/fonts/truetype/dejavu`) overrides the directory, which must hold `DejaVuSans.ttf` and `DejaVuSans-Bold.ttf`;
    - a missing font fails the render with `encode_failed` «Cover font not found: …»;
    - the `RENDERER_VERSION` default is `karaoke-render-2`, and bumping it re-renders unchanged revisions.
  - `docs/model-licenses.md`: add rows or paragraphs for Pillow (HPND, MIT-CMU style, permissive) and DejaVu fonts (Bitstream Vera Fonts licence plus public-domain changes: free use, modification and embedding; installed from Debian `fonts-dejavu-core`, not stored in the repository).

- [ ] **Step 4: Verify.** Run `docker compose -f deploy/docker-compose.yml config --quiet` (expected: no output, exit 0). Then build the worker image: `docker build -f deploy/worker.Dockerfile -t karaoke-worker:cover-check .` from an LF `git archive` export, the same way the stand is built. Then run `docker run --rm --entrypoint ls karaoke-worker:cover-check /usr/share/fonts/truetype/dejavu`. Expected: it lists `DejaVuSans.ttf` and `DejaVuSans-Bold.ttf`.

- [ ] **Step 5: Commit**

```bash
git add deploy/worker.Dockerfile .github/workflows/ci.yml docs/package-format.md docs/operations.md docs/model-licenses.md
git commit -m "build(worker): DejaVu fonts for generated covers; document covers"
```

---

### Task 6: `RENDERER_VERSION` default `karaoke-render-2`

**Files:**
- Modify: `internal/config/config.go:46,269`, `internal/config/config_test.go:211`
- Modify: `internal/packages/service.go:33`
- Modify: `deploy/docker-compose.yml:98`, `.env.example:23`, `README.md:179`

- [ ] **Step 1: Write the failing test.** In `config_test.go:211` change the expectation to `cfg.RendererVersion != "karaoke-render-2"`. Find a packages test that asserts `DefaultRendererVersion`, e.g. with `grep -rn "DefaultRendererVersion" internal --include=*_test.go`. If none exists, add one to `internal/packages/service_test.go`:

```go
func TestDefaultRendererVersionIsRender2(t *testing.T) {
	if DefaultRendererVersion != "karaoke-render-2" {
		t.Fatalf("DefaultRendererVersion = %q, want karaoke-render-2 (generated covers)", DefaultRendererVersion)
	}
}
```

- [ ] **Step 2: Run.** Run `go test ./internal/config/ ./internal/packages/`. Expected: FAIL on both.

- [ ] **Step 3: Implement.** Replace `karaoke-render-1` with `karaoke-render-2` in:
  - `config.go` (comment and default);
  - `service.go`;
  - `docker-compose.yml`;
  - `.env.example`;
  - `README.md` ("default `karaoke-render-2`").

- [ ] **Step 4: Run.** Run `go test ./internal/config/ ./internal/packages/` and then `go vet ./...`. Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/config/config.go internal/config/config_test.go internal/packages/service.go internal/packages/service_test.go deploy/docker-compose.yml .env.example README.md
git commit -m "feat(api): default renderer version karaoke-render-2 for generated covers"
```

---

### Task 7: Editor preview of the generated cover

**Files:**
- Create: `web/src/editor/coverColors.ts`, `web/src/editor/coverColors.test.ts`
- Modify: `web/src/editor/VisualizerSettings.tsx` (props, preview), `web/src/editor/VisualizerSettings.test.tsx`
- Modify: `web/src/editor/EditorPage.tsx:358`
- Modify: `web/src/editor/editor.css:645-659`

- [ ] **Step 1: Write the failing tests.** `web/src/editor/coverColors.test.ts`:

```ts
import { describe, expect, it } from 'vitest'
import { rotateHue } from './coverColors'

describe('rotateHue (mirrors the worker cover gradient)', () => {
  it.each([
    ['#ff0000', '#ffaa00'],
    ['#2b1055', '#551051'],
    ['#14141f', '#1b141f'],
    ['#808080', '#808080'],
    ['#f2c14e', '#b6f24e'],
    ['#0f2a3d', '#130f3d'],
    ['#FF0000', '#ffaa00'],
  ])('%s → %s', (color, expected) => {
    expect(rotateHue(color)).toBe(expected)
  })
})
```

In `VisualizerSettings.test.tsx`, pass `artist="Народная"` in `Harness` and add:

```tsx
  it('previews the generated cover with gradient, title and artist when no cover is selected', async () => {
    await open({}, { ...base(), background: '#2b1055' })
    const generated = document.querySelector<HTMLElement>('.generated-cover')!
    expect(generated.style.getPropertyValue('--cover-from')).toBe('#2b1055')
    expect(generated.style.getPropertyValue('--cover-to')).toBe('#551051')
    expect(generated).toHaveTextContent('Калинка')
    expect(generated).toHaveTextContent('Народная')
    expect(generated).toHaveAttribute('aria-hidden', 'true')
    expect(screen.getByText('Волна строится по звуку песни при сборке')).toBeInTheDocument()
  })
```

In the existing «previews the colours, title and cover» test, add `expect(document.querySelector('.generated-cover')).toBeNull()` and `expect(screen.queryByText('Волна строится по звуку песни при сборке')).toBeNull()`.

- [ ] **Step 2: Run.** Run the web command from the header. Expected: FAIL (module `./coverColors` not found; no `--cover-from`).

- [ ] **Step 3: Implement.** `web/src/editor/coverColors.ts`:

```ts
// Mirror of worker/karaoke_worker/cover.py rotate_hue: the generated cover's
// gradient runs from the theme background to that colour with its HSL hue
// rotated by 40°, keeping saturation and lightness (Python colorsys formulas).

const ONE_THIRD = 1 / 3
const ONE_SIXTH = 1 / 6
const TWO_THIRD = 2 / 3

function rgbToHls(r: number, g: number, b: number): [number, number, number] {
  const maxc = Math.max(r, g, b)
  const minc = Math.min(r, g, b)
  const l = (minc + maxc) / 2
  if (minc === maxc) return [0, l, 0]
  const s = l <= 0.5 ? (maxc - minc) / (maxc + minc) : (maxc - minc) / (2 - maxc - minc)
  const rc = (maxc - r) / (maxc - minc)
  const gc = (maxc - g) / (maxc - minc)
  const bc = (maxc - b) / (maxc - minc)
  let h = r === maxc ? bc - gc : g === maxc ? 2 + rc - bc : 4 + gc - rc
  h = (((h / 6) % 1) + 1) % 1
  return [h, l, s]
}

function v(m1: number, m2: number, hue: number): number {
  hue = ((hue % 1) + 1) % 1
  if (hue < ONE_SIXTH) return m1 + (m2 - m1) * hue * 6
  if (hue < 0.5) return m2
  if (hue < TWO_THIRD) return m1 + (m2 - m1) * (TWO_THIRD - hue) * 6
  return m1
}

function hlsToRgb(h: number, l: number, s: number): [number, number, number] {
  if (s === 0) return [l, l, l]
  const m2 = l <= 0.5 ? l * (1 + s) : l + s - l * s
  const m1 = 2 * l - m2
  return [v(m1, m2, h + ONE_THIRD), v(m1, m2, h), v(m1, m2, h - ONE_THIRD)]
}

/** #RRGGBB with its hue rotated by `degrees` (lowercase #rrggbb). */
export function rotateHue(hex: string, degrees = 40): string {
  const [r, g, b] = [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16) / 255)
  const [h, l, s] = rgbToHls(r, g, b)
  const out = hlsToRgb((h + degrees / 360) % 1, l, s)
  return '#' + out.map((c) => Math.round(c * 255).toString(16).padStart(2, '0')).join('')
}
```

In `VisualizerSettings.tsx`, add to the props:

```ts
  /** Shown on the generated-cover preview; empty for none. */
  artist?: string
```

and destructure `artist = ''`. Import `rotateHue`. Replace the `♪` span with:

```tsx
          <span
            className="generated-cover"
            aria-hidden="true"
            style={
              COLOR_RE.test(visualizer.background)
                ? ({ '--cover-from': visualizer.background, '--cover-to': rotateHue(visualizer.background) } as CSSProperties)
                : undefined
            }
          >
            <span className="generated-cover-wave" />
            <span className="generated-cover-title">{title}</span>
            {artist.trim() && <span className="generated-cover-artist">{artist}</span>}
          </span>
```

(add `type CSSProperties` to the react import). After the preview `div`, when `!selectedCover`:

```tsx
      {!selectedCover && <p className="muted field-hint">Волна строится по звуку песни при сборке</p>}
```

In `EditorPage.tsx:358`, pass `artist={production?.artist ?? ''}`.

In `editor.css`, replace the `.generated-cover` rule (keep the shared `img, .generated-cover` size rule but enlarge both to `6rem`):

```css
.generated-cover {
  position: relative;
  display: flex;
  flex-direction: column;
  justify-content: flex-end;
  padding: 0.35rem;
  overflow: hidden;
  background: linear-gradient(135deg, var(--cover-from, currentColor), var(--cover-to, currentColor));
  font-size: 0.6rem;
  line-height: 1.15;
}

.generated-cover-wave {
  position: absolute;
  top: 0.5rem;
  right: 0.5rem;
  width: 1.6rem;
  height: 1.6rem;
  border-radius: 50%;
  border: 3px dotted currentColor;
}

.generated-cover-title {
  font-weight: 700;
  overflow-wrap: anywhere;
  display: -webkit-box;
  -webkit-line-clamp: 3;
  -webkit-box-orient: vertical;
  overflow: hidden;
}

.generated-cover-artist {
  opacity: 0.7;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
```

- [ ] **Step 4: Run.** Run the web command from the header. Expected: all tests pass and the build succeeds.

- [ ] **Step 5: Commit**

```bash
git add web/src/editor/coverColors.ts web/src/editor/coverColors.test.ts web/src/editor/VisualizerSettings.tsx web/src/editor/VisualizerSettings.test.tsx web/src/editor/EditorPage.tsx web/src/editor/editor.css
git commit -m "feat(editor): preview the generated cover with gradient, title and artist"
```

---

### Task 8: Full verification and stand check

- [ ] **Step 1:** Worker on the host: `uv run --locked --directory worker pytest -m "not slow" -q`. Expected: pass; the font tests skip.
- [ ] **Step 2:** Cover tests with fonts: the Docker command from the header. Expected: no skips, all pass.
- [ ] **Step 3:** Go: `go test ./...` and `go vet ./...`. Expected: pass.
- [ ] **Step 4:** Web: the Node 22 Docker command. Expected: pass and build.
- [ ] **Step 5:** Stand (`karaoke`, http://localhost:18080):
  - Rebuild the `karaoke-worker:local` and `karaoke-api:local` images from an LF `git archive HEAD` export, keeping the old images tagged for rollback.
  - Check the stand env file for an explicit `KARAOKE_RENDERER_VERSION` / `RENDERER_VERSION`.
  - Restart `worker` and `api` with `up -d --no-build --no-deps`.
  - In the editor, render a production that has no uploaded cover, download `cover.jpg` from the new package and look at it (view the image).
- [ ] **Step 6:** Request an independent code review of the branch diff against `chore/project-baseline`. Fix Critical/Important findings and re-review.
