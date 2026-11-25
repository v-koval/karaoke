import { describe, expect, it } from 'vitest'
import {
  clampViewport,
  contentSize,
  hitTest,
  msToX,
  noteRect,
  pitchToY,
  RESIZE_HANDLE_PX,
  xToMs,
  yToPitch,
  zoomAt,
  type Viewport,
} from './geometry'

const vp = (over: Partial<Viewport> = {}): Viewport => ({ pxPerMs: 0.1, rowHeight: 10, scrollX: 0, scrollY: 0, ...over })

describe('geometry', () => {
  it('converts milliseconds to x under zoom and scroll', () => {
    expect(msToX(1000, vp())).toBe(100)
    expect(msToX(1000, vp({ pxPerMs: 0.2 }))).toBe(200)
    expect(msToX(1000, vp({ scrollX: 30 }))).toBe(70)
  })

  it('inverts x to milliseconds as integers', () => {
    expect(xToMs(100, vp())).toBe(1000)
    expect(xToMs(70, vp({ scrollX: 30 }))).toBe(1000)
    expect(xToMs(33, vp({ pxPerMs: 0.3 }))).toBe(110)
    expect(xToMs(-50, vp())).toBe(0)
  })

  it('round-trips ms through x for any zoom/scroll', () => {
    for (const v of [vp(), vp({ pxPerMs: 0.05, scrollX: 400 }), vp({ pxPerMs: 1, scrollX: 12345 })]) {
      for (const ms of [0, 1, 999, 123456]) {
        const x = msToX(ms, v)
        if (x >= 0) expect(xToMs(x, v)).toBe(ms)
      }
    }
  })

  it('places pitch 127 at the top row', () => {
    expect(pitchToY(127, vp())).toBe(0)
    expect(pitchToY(0, vp())).toBe(1270)
    expect(pitchToY(60, vp({ scrollY: 100 }))).toBe(570)
  })

  it('inverts y to a clamped pitch', () => {
    expect(yToPitch(0, vp())).toBe(127)
    expect(yToPitch(9.9, vp())).toBe(127)
    expect(yToPitch(10, vp())).toBe(126)
    expect(yToPitch(575, vp({ scrollY: 100 }))).toBe(60)
    expect(yToPitch(-100, vp())).toBe(127)
    expect(yToPitch(99999, vp())).toBe(0)
  })

  it('round-trips pitch through the row centre', () => {
    const v = vp({ rowHeight: 14, scrollY: 333 })
    for (const pitch of [0, 21, 60, 108, 127]) expect(yToPitch(pitchToY(pitch, v) + v.rowHeight / 2, v)).toBe(pitch)
  })

  it('computes note rectangles', () => {
    expect(noteRect({ pitch: 60, start_ms: 500, duration_ms: 250 }, vp({ scrollX: 10 }))).toEqual({ x: 40, y: 670, w: 25, h: 10 })
  })

  it('keeps very short notes clickable', () => {
    expect(noteRect({ pitch: 60, start_ms: 0, duration_ms: 1 }, vp()).w).toBe(2)
  })

  it('hit-tests body and resize handle, topmost note first', () => {
    const notes = [
      { id: 'a', pitch: 60, start_ms: 0, duration_ms: 1000 },
      { id: 'b', pitch: 60, start_ms: 500, duration_ms: 1000 },
    ]
    const y = pitchToY(60, vp()) + 5
    expect(hitTest(notes, 10, y, vp())).toEqual({ noteId: 'a', part: 'body' })
    expect(hitTest(notes, 60, y, vp())).toEqual({ noteId: 'b', part: 'body' })
    expect(hitTest(notes, 150 - RESIZE_HANDLE_PX / 2, y, vp())).toEqual({ noteId: 'b', part: 'end' })
    expect(hitTest(notes, 60, y + 10, vp())).toBeNull()
  })

  it('reports content size', () => {
    expect(contentSize(4000, vp())).toEqual({ width: 400, height: 1280 })
  })

  it('clamps scroll to content', () => {
    expect(clampViewport(vp({ scrollX: -5, scrollY: 5000 }), 4000, { width: 300, height: 200 })).toMatchObject({ scrollX: 0, scrollY: 1080 })
    expect(clampViewport(vp({ scrollX: 900 }), 4000, { width: 300, height: 200 }).scrollX).toBe(100)
    expect(clampViewport(vp({ scrollX: 900 }), 4000, { width: 1000, height: 2000 })).toMatchObject({ scrollX: 0, scrollY: 0 })
  })

  it('zooms around an anchor x keeping its time fixed', () => {
    const before = vp({ scrollX: 100 })
    const after = zoomAt(before, 2, 50)
    expect(after.pxPerMs).toBeCloseTo(0.2)
    expect(xToMs(50, after)).toBe(xToMs(50, before))
  })

  it('bounds zoom', () => {
    expect(zoomAt(vp(), 1000, 0).pxPerMs).toBe(2)
    expect(zoomAt(vp(), 0.00001, 0).pxPerMs).toBe(0.01)
  })
})
