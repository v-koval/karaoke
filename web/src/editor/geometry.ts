// Pure piano-roll coordinate conversions. Canvas coordinates are CSS pixels
// relative to the canvas' top-left corner; time grows to the right and pitch
// 127 is the top row. One Viewport describes zoom (pxPerMs, rowHeight) and
// scroll (scrollX/scrollY, in content pixels), and every conversion and its
// inverse use it, so pointer hits always match what was drawn.

export interface Viewport {
  /** Horizontal zoom: CSS pixels per millisecond. */
  pxPerMs: number
  /** Vertical zoom: CSS pixels per semitone row. */
  rowHeight: number
  scrollX: number
  scrollY: number
}

export interface Size {
  width: number
  height: number
}

export interface Rect {
  x: number
  y: number
  w: number
  h: number
}

export const PITCHES = 128
export const MIN_PX_PER_MS = 0.01
export const MAX_PX_PER_MS = 2
/** Width of the grab zone at a note's right edge that resizes instead of moving. */
export const RESIZE_HANDLE_PX = 6
const MIN_NOTE_PX = 2

export function msToX(ms: number, vp: Viewport): number {
  return ms * vp.pxPerMs - vp.scrollX
}

/** Inverse of msToX, rounded to whole milliseconds and never negative. */
export function xToMs(x: number, vp: Viewport): number {
  return Math.max(0, Math.round((x + vp.scrollX) / vp.pxPerMs))
}

export function pitchToY(pitch: number, vp: Viewport): number {
  return (PITCHES - 1 - pitch) * vp.rowHeight - vp.scrollY
}

/** The pitch whose row contains y, clamped to 0–127. */
export function yToPitch(y: number, vp: Viewport): number {
  const row = Math.floor((y + vp.scrollY) / vp.rowHeight)
  return Math.min(PITCHES - 1, Math.max(0, PITCHES - 1 - row))
}

export function noteRect(note: { pitch: number; start_ms: number; duration_ms: number }, vp: Viewport): Rect {
  return {
    x: msToX(note.start_ms, vp),
    y: pitchToY(note.pitch, vp),
    w: Math.max(MIN_NOTE_PX, note.duration_ms * vp.pxPerMs),
    h: vp.rowHeight,
  }
}

export interface Hit {
  noteId: string
  /** 'end' is the resize handle at the note's right edge. */
  part: 'body' | 'end'
}

/** The note under (x, y); later notes are drawn on top and win. */
export function hitTest(
  notes: readonly { id: string; pitch: number; start_ms: number; duration_ms: number }[],
  x: number,
  y: number,
  vp: Viewport,
): Hit | null {
  for (let i = notes.length - 1; i >= 0; i--) {
    const r = noteRect(notes[i], vp)
    if (x < r.x || x > r.x + r.w || y < r.y || y >= r.y + r.h) continue
    const handle = Math.min(RESIZE_HANDLE_PX, r.w / 2)
    return { noteId: notes[i].id, part: x >= r.x + r.w - handle ? 'end' : 'body' }
  }
  return null
}

export function contentSize(durationMs: number, vp: Viewport): Size {
  return { width: durationMs * vp.pxPerMs, height: PITCHES * vp.rowHeight }
}

/** Keeps scroll inside the content for a canvas of the given size. */
export function clampViewport(vp: Viewport, durationMs: number, canvas: Size): Viewport {
  const content = contentSize(durationMs, vp)
  return {
    ...vp,
    scrollX: Math.min(Math.max(0, content.width - canvas.width), Math.max(0, vp.scrollX)),
    scrollY: Math.min(Math.max(0, content.height - canvas.height), Math.max(0, vp.scrollY)),
  }
}

/** Multiplies horizontal zoom by factor, keeping the time under anchorX fixed. */
export function zoomAt(vp: Viewport, factor: number, anchorX: number): Viewport {
  const pxPerMs = Math.min(MAX_PX_PER_MS, Math.max(MIN_PX_PER_MS, vp.pxPerMs * factor))
  const ms = (anchorX + vp.scrollX) / vp.pxPerMs
  return { ...vp, pxPerMs, scrollX: ms * pxPerMs - anchorX }
}
