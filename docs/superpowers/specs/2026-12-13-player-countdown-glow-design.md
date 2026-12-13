# Player: countdown bar and glowing word highlight

Status: approved 2026-12-13. Scope: web player only (`web/src/packages/KaraokePlayerCore.tsx`, `web/src/packages/player.css`). No worker, package, API or schema changes.

## 1. Countdown bar before a line after a long pause

- Gap: from the end of the previous line (or 0 ms, for the first line) to the start of the next line's first word (the line's `start_ms` when it has no words).
- A gap of at least `COUNTDOWN_MIN_GAP_MS = 5000` gets a countdown bar.
- The bar is drawn above the next line, which the captions already show during the gap. It fills left to right over the whole gap: progress = `(ms - gapStart) / (singStart - gapStart)`, clamped to [0, 1]. It disappears when singing starts (`ms >= singStart`).
- Pure function `countdownFor(lines, ms): { line: number; progress: number } | null`, derived from `ms` only, so seeking, pausing and fullscreen need no extra state.
- The bar is `aria-hidden` (it would otherwise announce at frame rate).
- High contrast: solid `#ffff00` fill, white outline.

## 2. Active word: progressive fill and glow

- Word progress = `(ms - start_ms) / (end_ms - start_ms)` clamped to [0, 1] (1 for a zero-length word), exposed on the active word as the CSS variable `--word-progress` (percentage).
- The active word is filled left to right with `--caption-active` over `--caption-fg` via a hard-stop `linear-gradient` and `background-clip: text` (transparent text colour).
- Glow uses `filter: drop-shadow(...)` (not `text-shadow`, which would paint over the clipped gradient): the dark legibility shadow plus a warm glow `--caption-glow`. The underline is removed.
- Sung words keep `--caption-sung` with a faint residual glow.
- High contrast keeps today's inverted yellow block with black text: no gradient, no glow.
- Without `background-clip: text` support (`@supports not`) the active word is plain `--caption-active` with the glow.

## Testing

- Unit: `countdownFor` (threshold below/at 5 s, first line from 0, mid-gap progress, `null` once singing starts or inside a line, short gaps), `wordProgress` (clamping, zero-length word).
- Component: the bar appears with the expected progress during a long gap and is absent during short gaps and while a line is active; the active word carries `--word-progress`.
- Web tests run in Docker on Node 22.
