import { describe, expect, it } from 'vitest'
import { octaveLabels, rulerLabels } from './rollMarks'
import type { Viewport } from './geometry'

const vp = (over: Partial<Viewport> = {}): Viewport => ({ pxPerMs: 0.1, rowHeight: 12, scrollX: 0, scrollY: 0, ...over })

describe('octaveLabels', () => {
  it('labels every visible C with scientific pitch names', () => {
    // pitch 127 is at the top; scroll so rows for pitches 47..72 are visible
    const v = vp({ scrollY: (127 - 72) * 12 })
    const labels = octaveLabels(v, 300)
    expect(labels.map((l) => l.label)).toEqual(['C5', 'C4', 'C3'])
    expect(labels.find((l) => l.label === 'C4')!.pitch).toBe(60)
    expect(labels[0].y).toBe(0)
  })
})

describe('rulerLabels', () => {
  const beats = Array.from({ length: 40 }, (_, i) => i * 500) // 120 BPM

  it('numbers bars every four beats', () => {
    const labels = rulerLabels(beats, vp(), 1000)
    expect(labels.slice(0, 3)).toEqual([
      { x: 0, label: '1' },
      { x: 200, label: '2' },
      { x: 400, label: '3' },
    ])
  })

  it('thins labels that would be closer than the minimum gap', () => {
    const labels = rulerLabels(beats, vp({ pxPerMs: 0.01 }), 1000) // bars 20 px apart
    expect(labels.map((l) => l.label)).toEqual(['1', '3', '5', '7', '9'])
  })

  it('skips bars outside the visible width', () => {
    const labels = rulerLabels(beats, vp({ scrollX: 250 }), 400)
    expect(labels.map((l) => l.label)).toEqual(['3', '4'])
  })
})
