import { msToX, pitchToY, yToPitch, type Viewport } from './geometry'
import { noteName } from './gm'

export interface OctaveLabel {
  pitch: number
  /** Top of the pitch row, canvas pixels. */
  y: number
  label: string
}

/** A label for every C row visible in a canvas of the given height, top to bottom. */
export function octaveLabels(vp: Viewport, height: number): OctaveLabel[] {
  const out: OctaveLabel[] = []
  for (let p = yToPitch(0, vp); p >= yToPitch(height, vp); p--) {
    if (p % 12 === 0) out.push({ pitch: p, y: pitchToY(p, vp), label: noteName(p) })
  }
  return out
}

export interface RulerLabel {
  x: number
  label: string
}

export const BEATS_PER_BAR = 4
export const RULER_MIN_GAP_PX = 40

/** Bar numbers for visible bars, dropping any closer than minGap to the previous kept label. */
export function rulerLabels(beats: readonly number[], vp: Viewport, width: number, minGap = RULER_MIN_GAP_PX): RulerLabel[] {
  const out: RulerLabel[] = []
  let last = Number.NEGATIVE_INFINITY
  let step = 1
  // Pick a constant bar stride so thinned labels stay evenly spaced.
  if (beats.length > BEATS_PER_BAR) {
    const barPx = (beats[BEATS_PER_BAR] - beats[0]) * vp.pxPerMs
    if (barPx > 0 && barPx < minGap) step = Math.ceil(minGap / barPx)
  }
  for (let i = 0; i < beats.length; i += BEATS_PER_BAR) {
    const bar = i / BEATS_PER_BAR
    if (bar % step !== 0) continue
    const x = msToX(beats[i], vp)
    if (x < 0 || x > width) continue
    if (x - last < minGap && out.length > 0) continue
    out.push({ x, label: String(bar + 1) })
    last = x
  }
  return out
}
