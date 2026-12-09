# Generated default cover: gradient, song wave and title

Date: 2026-12-09. Status: design approved in conversation; awaiting spec review.

## Problem

A production without an uploaded cover gets a placeholder from the worker: the
theme background with a foreground frame and a centre block
(`worker/karaoke_worker/adapters/video.py`, `cover_command`). Every such package
looks the same and says nothing about the song. The editor preview shows «♪»
for it.

## Decisions (from the conversation)

- Generation is local only. No external image services or AI APIs. Song titles
  and audio never leave the server. The project rules are unchanged: «Внешние AI
  API не используются», «Пользовательские песни, их названия и отчёты остаются
  локальными».
- One combined style, not a choice of styles: a gradient from the theme colours,
  a circular wave built from the song, and the title with the artist.
- A local diffusion model is out of scope. It may be a later, separate project.
- An uploaded cover (`visualizer.cover_asset`) still takes precedence and is
  unchanged.

## Scope

- Worker: a new cover renderer module, used by `render._cover` when the job
  input has `cover: null`. Pillow is added to the worker dependencies.
- Worker image and CI: the `fonts-dejavu-core` Debian/Ubuntu package.
- API config: the `RENDERER_VERSION` default becomes `karaoke-render-2`.
- Web editor: the generated-cover preview in `VisualizerSettings`.
- Docs: package format, operations (font, renderer version), licences.
- No schema, contract, migration or manifest changes. `cover.jpg` keeps its path,
  type (`image/jpeg`) and size (720×720).

## Behaviour

### Where it is drawn

`render._cover` keeps its structure:

- With an uploaded cover, `cover_from_image_command` is used as today.
- Without one, the new renderer draws the image from:
  - the final mixed WAV of this render (already produced before the cover step);
  - the visualizer colours;
  - `production.title` and `production.artist` from the job input.

The result is written to `cover.jpg` (JPEG, quality 92, 720×720, RGB). The same
file feeds the audio-source visualizer video, which scales it to 360 px as
today. The `encode_failed` "produced no cover image" check stays.

The cover step needs the WAV, so it runs after the mix. Today's order
(audio encode, then `_cover`) already allows that. The WAV path is passed to
`_cover`.

### Layout (720×720)

**Background.** A diagonal linear gradient, top-left to bottom-right:

- It starts at the theme `background`.
- It ends at the same colour with its HSL hue rotated by +40°, with the same
  saturation and lightness.
- A grey background (saturation 0) gives a flat gradient; that is accepted.
- Keeping lightness means the author's chosen foreground keeps roughly the
  contrast they chose.

**Wave.**

- Placement: a ring centred at (504, 196), with an inner radius of 56 px and a
  hub disc of radius 40 px. The longest ray (radius 176) ends at y = 372,
  above the text area.
- Rays: 96 rays at equal angles, starting at 12 o'clock and going clockwise.
  The whole song maps once around the circle.
- Ray length:
  - the mono mix is split into 96 equal sample ranges;
  - for each range, its RMS is divided by the largest of the 96 RMS values;
  - ray length = 8 + 112 × that normalized RMS, in px;
  - a silent or all-zero mix gives every ray length 8, an even ring.
- Rays: 6 px wide with round caps, drawn in the theme `foreground`.
- If the WAV cannot be read or holds no samples, the render fails with
  `encode_failed`. No placeholder wave is drawn.

**Text.** It goes in the left/bottom area: left margin 48 px, max width 624 px,
baseline area from y = 380 down to y = 672.

- Title:
  - font: DejaVu Sans Bold, in the theme `foreground`;
  - it wraps on spaces to at most 3 lines; a single word wider than the box
    is broken by characters;
  - start size 64 px; if the wrapped text does not fit, it shrinks in 4 px
    steps down to 36 px;
  - if 3 lines at 36 px still do not fit, the third line ends with «…».
- Artist (if non-empty after trimming):
  - one line under the title, DejaVu Sans at 32 px;
  - the theme `foreground` at 70 % opacity over the gradient;
  - ellipsized to the width.
- The block is bottom-aligned at y = 672: with no artist the title sits lower.
- An empty title is not possible: the API requires one. If it were empty, the
  render fails with `invalid_input`; nothing is guessed.

**Determinism.** The same WAV, colours, title, artist, font files and Pillow
version give byte-identical JPEG output. No randomness and no clock are used.

### Font

- The fonts are DejaVu Sans and DejaVu Sans Bold from `fonts-dejavu-core`,
  installed in `deploy/worker.Dockerfile`.
- Font files are not committed to the repository.
- The worker setting `COVER_FONT_DIR` (default
  `/usr/share/fonts/truetype/dejavu`) gives the directory holding
  `DejaVuSans.ttf` and `DejaVuSans-Bold.ttf`.
- A missing or unreadable font fails the render with `encode_failed` and the
  message «Cover font not found: <path>». There is no silent fallback to a
  bitmap or Latin-only font.

### Renderer version

- The `RENDERER_VERSION` default becomes `karaoke-render-2` in:
  - `internal/config/config.go`;
  - `internal/packages/service.go` (`DefaultRendererVersion`);
  - `deploy/docker-compose.yml`;
  - README.
- Rendering an unchanged revision again then builds a new package with the new
  cover, instead of returning the old one by config hash.
- Published packages are untouched.

### Editor preview

- The preview is shown when no uploaded cover is selected (`!selectedCover`).
  `<span class="generated-cover">♪</span>` becomes an approximate generated
  cover. All of it is decorative (`aria-hidden`), since the preview already has
  `role="img"` and an aria-label:
  - a square with a CSS linear gradient from `background` to the hue-rotated
    colour, using the same +40° rule;
  - the production title and the artist (if any) in `foreground`;
  - a static ring icon in `foreground` where the wave goes.
- The preview's caption, visible text, reads «Волна строится по звуку песни при
  сборке».
- The hue rotation is one small pure function in the web code, unit-tested
  against the worker's values for a few colours.
- The props gain `artist?: string | null`; the editor page passes the
  production's artist.

### Licences and dependencies

- Pillow (HPND licence) becomes a direct base dependency of the worker: the
  CI `python` job installs only `--extra dev`, and `render.py`, which those
  tests import, imports the cover module. Pillow 13.0.0 was already pinned in
  `worker/uv.lock` as a transitive dependency, so nothing new is downloaded.
- DejaVu fonts use the Bitstream Vera / DejaVu licence (free use and
  embedding); `docs/model-licenses.md` records both.

## Error handling

| Situation | Result |
|---|---|
| Uploaded cover selected | Unchanged path (`cover_from_image_command`). |
| Font file missing | Render fails, `encode_failed`, «Cover font not found: …». |
| WAV unreadable or empty | Render fails, `encode_failed`. |
| Empty title in input | Render fails, `invalid_input`. |
| Silent song | Even ring of minimum-length rays; render succeeds. |
| Very long title | Shrinks to 36 px, 3 lines, «…». |

## Testing

- **Worker unit tests** (pytest, `tests/test_cover.py`):
  - output is 720×720 RGB JPEG;
  - two runs with the same input are byte-identical;
  - two different WAVs give different images;
  - a silent WAV succeeds;
  - a long title with no artist succeeds;
  - a Cyrillic title renders: the text region has foreground-coloured pixels;
  - the gradient corner pixels match the background and the rotated colour
    within a tolerance;
  - the hue-rotation function matches known values;
  - a missing font directory raises the `encode_failed` error with its message.
- Tests needing the font are skipped with an explicit reason when
  `COVER_FONT_DIR` has no DejaVu fonts. The CI worker job installs
  `fonts-dejavu-core`, so they run there.
- **Render pipeline tests:** `_cover` without a cover asset calls the new
  renderer with the WAV, colours, title and artist. With an asset, the FFmpeg
  path is unchanged. `cover_command` and its tests are removed.
- **Go:** config and package tests expecting `karaoke-render-1` are updated to
  `karaoke-render-2`.
- **Web:**
  - `VisualizerSettings` without a selected cover shows the title, the artist
    and the caption, with a gradient style built from the colours;
  - with a cover, the image is shown as today;
  - the hue-rotation unit test.
- The full frontend suite and build run in Node 22 Docker. The worker
  `pytest -m 'not slow'` and Go tests stay green.
