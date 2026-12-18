import { describe, expect, it, vi } from 'vitest'
import { applyTrack, attachTrackSync, driftStep } from './trackSync'

class FakeMedia extends EventTarget {
  currentTime = 0
  playbackRate = 1
  paused = true
  muted = false
  volume = 1
  readyState = 4
  play = vi.fn(() => {
    this.paused = false
    return Promise.resolve()
  })
  pause = vi.fn(() => {
    this.paused = true
  })
  fire(type: string) {
    this.dispatchEvent(new Event(type))
  }
}
const asMedia = (m: FakeMedia) => m as unknown as HTMLMediaElement

describe('driftStep', () => {
  it('keeps the video rate when in sync', () => {
    expect(driftStep(10, 10.02, 1)).toEqual({ rate: 1 })
  })
  it('nudges the rate for small drift', () => {
    expect(driftStep(10, 10.1, 1)).toEqual({ rate: 0.97 })
    expect(driftStep(10, 9.9, 1)).toEqual({ rate: 1.03 })
  })
  it('seeks for large drift', () => {
    expect(driftStep(10, 10.5, 1.25)).toEqual({ rate: 1.25, seek: 10 })
  })
})

describe('applyTrack', () => {
  it('mutes the video only when the original is selected and ready', () => {
    const v = new FakeMedia()
    const a = new FakeMedia()
    applyTrack(asMedia(v), asMedia(a), 'original', true)
    expect([v.muted, a.muted]).toEqual([true, false])
    applyTrack(asMedia(v), asMedia(a), 'original', false)
    expect([v.muted, a.muted]).toEqual([false, true])
    applyTrack(asMedia(v), asMedia(a), 'accompaniment', true)
    expect([v.muted, a.muted]).toEqual([false, true])
  })
})

describe('attachTrackSync', () => {
  it('follows play, pause, seek and drift without touching the video', () => {
    const v = new FakeMedia()
    const a = new FakeMedia()
    const detach = attachTrackSync(asMedia(v), asMedia(a))
    v.currentTime = 5
    v.paused = false
    v.fire('playing')
    expect(a.currentTime).toBe(5)
    expect(a.play).toHaveBeenCalled()
    v.currentTime = 30
    v.fire('seeking')
    expect(a.currentTime).toBe(30)
    a.currentTime = 30.1
    v.fire('timeupdate')
    expect(a.playbackRate).toBe(0.97)
    v.paused = true
    v.fire('pause')
    expect(a.pause).toHaveBeenCalled()
    expect(v.play).not.toHaveBeenCalled()
    expect(v.pause).not.toHaveBeenCalled()
    detach()
    v.currentTime = 50
    v.fire('seeking')
    expect(a.currentTime).toBe(30.1)
  })

  it('mirrors the video volume', () => {
    const v = new FakeMedia()
    const a = new FakeMedia()
    attachTrackSync(asMedia(v), asMedia(a))
    v.volume = 0.4
    v.fire('volumechange')
    expect(a.volume).toBe(0.4)
  })
})
