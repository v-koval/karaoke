import { describe, expect, it } from 'vitest'
import { frameSamples, parseWaves, waveBand } from './waves'

const b64 = (bytes: number[]) => btoa(String.fromCharCode(...bytes.map((b) => (b + 256) % 256)))
const doc = (over: Record<string, unknown> = {}) => ({
  version: 1, fps: 30, points: 2, frames: 2, color: '#F4F4F5',
  tracks: { accompaniment: b64([1, -1, 2, -2]), original: b64([10, -10, 20, -20]) },
  ...over,
})

describe('parseWaves', () => {
  it('decodes both tracks as int8', () => {
    const w = parseWaves(doc())!
    expect(w.color).toBe('#F4F4F5')
    expect(Array.from(w.tracks.accompaniment)).toEqual([1, -1, 2, -2])
    expect(Array.from(w.tracks.original!)).toEqual([10, -10, 20, -20])
  })

  it('accepts a document without the original track', () => {
    const d = doc({ tracks: { accompaniment: b64([0, 0, 0, 0]) } })
    expect(parseWaves(d)!.tracks.original).toBeUndefined()
  })

  it.each([
    ['wrong version', { version: 2 }],
    ['bad colour', { color: 'red' }],
    ['length mismatch', { frames: 3 }],
    ['missing accompaniment', { tracks: {} }],
    ['bad base64', { tracks: { accompaniment: '***' } }],
  ])('rejects %s', (_name, over) => {
    expect(parseWaves(doc(over))).toBeNull()
  })
})

describe('frameSamples', () => {
  it('returns the frame at the time, clamped to the last frame', () => {
    const w = parseWaves(doc())!
    expect(Array.from(frameSamples(w, 'accompaniment', 0))).toEqual([1, -1])
    expect(Array.from(frameSamples(w, 'accompaniment', 40))).toEqual([2, -2])
    expect(Array.from(frameSamples(w, 'original', 99_999))).toEqual([20, -20])
  })

  it('falls back to the backing track when the original is absent', () => {
    const w = parseWaves(doc({ tracks: { accompaniment: b64([1, -1, 2, -2]) } }))!
    expect(Array.from(frameSamples(w, 'original', 0))).toEqual([1, -1])
  })
})

describe('waveBand', () => {
  it('places the band like the former burned-in wave inside a letterboxed video', () => {
    // 1280x720 video shown in a 1000x1000 box: content 1000x562.5, top 218.75
    const band = waveBand({ width: 1000, height: 1000 }, { width: 1280, height: 720 })
    expect(band.x).toBe(0)
    expect(band.width).toBe(1000)
    expect(band.height).toBeCloseTo(562.5 * 200 / 720)
    expect(band.y).toBeCloseTo(218.75 + 562.5 * (720 - 60 - 200) / 720)
  })

  it('uses the full box when the video size is unknown', () => {
    expect(waveBand({ width: 1280, height: 720 }, { width: 0, height: 0 })).toEqual({ x: 0, y: 460, width: 1280, height: 200 })
  })
})
