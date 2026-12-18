# Player: waveform modes and original-track switch

Date: 2026-12-19
Status: approved

## Requests

1. Participants want the background sound wave in three modes: normal (as now), pale, off.
2. Participants want to switch between the backing track and the original track,
   ideally without interrupting playback.

Both choices are remembered per browser (`localStorage`), never in server-side
user settings.

## Decisions

- The original audio is **always** published with a package. This lifts the
  former rule "the source's own audio is never mapped into any published
  medium"; the rule becomes "the original is published only as
  `audio/original.m4a`, never mixed into the video".
- The wave is drawn **in the browser** from a precomputed envelope instead of
  being burned into the video by FFmpeg `showwaves`.
- Old packages are not migrated. Controls whose files are missing are hidden;
  re-rendering and republishing upgrades a package.

## 1. Package (worker + server)

- `visualizer_command` no longer adds `showwaves`; the video keeps background,
  cover and the backing-track audio.
- New package files:
  - `audio/original.m4a`: the source audio (for video sources, the audio stream
    of the selected source), AAC, trimmed/padded to the production duration.
  - `visualizer/wave-accompaniment.json`, `visualizer/wave-original.json`:
    `{ "version": 1, "fps": 30, "points": 128, "frames": N, "data": "<base64 int8>" }`,
    `N * points` signed samples, frame `i` covers `[i/fps, (i+1)/fps)`.
    Produced only when `visualizer.show_wave` is set.
- `manifest.py` and `internal/packages/verify.go` know the new files; wave files
  are optional, `audio/original.m4a` is required for new packages but tolerated
  as absent for existing stored manifests.
- `ParticipantMedia` additionally signs `original` and `wave.accompaniment` /
  `wave.original` when present in the manifest (fields omitted otherwise).
  The staff player gets the same URLs through the existing signed-URL API.
- Doc comments stating that source audio is never published are rewritten.

## 2. Audio and seamless switching

- `<video>` stays the master clock (captions unchanged) and carries the backing track.
- A hidden `<audio>` element plays `original.m4a`. Both play at all times;
  switching toggles `muted` on one and the other (works on iOS, where `volume`
  is read-only).
- The audio follows the video: play, pause, seeking/seeked, ratechange, ended.
  Drift correction on each animation frame while playing:
  - |drift| ≤ 40 ms: `playbackRate = video.playbackRate`;
  - 40–150 ms: rate nudged by ±3% toward the video;
  - > 150 ms: `audio.currentTime = video.currentTime`.
- While the original is not yet playable (`readyState < HAVE_FUTURE_DATA`) the
  backing track stays audible and the switch shows a loading state; it flips
  once the audio can play. On an original-track media error the player falls
  back to the backing track and shows a short notice.

## 3. Wave in the player

- A `<canvas>` overlay at the bottom of the stage (same geometry as the former
  burned-in wave: full width, 200/720 of the height, 60/720 above the bottom)
  draws the frame `floor(currentTime * fps)` of the selected track's envelope
  as a centered line (`cline` look) in `visualizer.foreground`.
- Modes: `normal` (opacity 1), `pale` (opacity 0.35), `off` (canvas not rendered).
- The foreground colour comes from `visualizer.json`, signed alongside the wave
  files.

## 4. Controls and persistence

- In `.karaoke-controls`: a select "Волна" (Обычная / Бледная / Выкл) and a
  two-state switch "Минусовка / Оригинал".
- Keys `karaoke.player.wave` (`normal|pale|off`, default `normal`) and
  `karaoke.player.track` (`accompaniment|original`, default `accompaniment`) in
  `localStorage`, accessed through a helper modelled on `web/src/accompaniment.ts`
  (try/catch, in-memory fallback, invalid values ignored).
- The existing caption size and "Высокий контраст" choices are remembered the
  same way: `karaoke.player.caption-size` (`small|medium|large|xlarge`, default
  `medium`) and `karaoke.player.contrast` (`high|normal`, default `normal`).
- A control is hidden when its files are absent from the descriptor.
- Implementation note: one `visualizer/waves.json` holds both tracks and the
  wave colour (instead of two wave files); 64 points per frame.

## 5. Testing

- Worker: visualizer command has no `showwaves`; render produces
  `audio/original.m4a` and the wave files (only with `show_wave`); envelope
  encoder unit tests.
- Go: manifest/verify accept the new files; participant media signs them when
  present and omits them when absent.
- Vitest: track switch toggles mute flags without pausing; audio follows seek /
  pause; drift correction branches; wave modes render/hide the canvas;
  preferences persisted and restored; storage failure fallback; catalog tests
  that assert empty storage keep passing (they don't render the player, or the
  assertion is narrowed to auth keys).
- E2E fake APIs return the new descriptor fields.

## Out of scope

- Bulk re-rendering of existing packages.
- Volume mixing between tracks (e.g. "original vocals at 30%").
