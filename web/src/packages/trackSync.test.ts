import { describe, expect, it, vi } from 'vitest'
import { attachTrackSync, driftStep, trackMutes } from './trackSync'

class FakeMedia extends EventTarget {
  currentTime = 0
  playbackRate = 1
  paused = true
  muted = false
  volume = 1
  readyState = 4
  seeking = false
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

describe('trackMutes', () => {
  it('mutes the video only while the original is heard, and both for a muted viewer', () => {
    expect(trackMutes(true, false)).toEqual({ video: true, audio: false })
    expect(trackMutes(false, false)).toEqual({ video: false, audio: true })
    expect(trackMutes(true, true)).toEqual({ video: true, audio: true })
    expect(trackMutes(false, true)).toEqual({ video: true, audio: true })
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

  it('copies the volume when attached', () => {
    const v = new FakeMedia()
    const a = new FakeMedia()
    v.volume = 0.25
    attachTrackSync(asMedia(v), asMedia(a))
    expect(a.volume).toBe(0.25)
  })

  it('does not re-seek an original that is still seeking or cannot play yet', () => {
    const v = new FakeMedia()
    const a = new FakeMedia()
    attachTrackSync(asMedia(v), asMedia(a))
    v.paused = false
    v.currentTime = 10
    a.currentTime = 8
    a.readyState = 2
    v.fire('timeupdate')
    expect(a.currentTime).toBe(8)
    a.readyState = 4
    a.seeking = true
    v.fire('timeupdate')
    expect(a.currentTime).toBe(8)
    a.seeking = false
    v.fire('timeupdate')
    expect(a.currentTime).toBe(10)
  })

  it('reports a refused play of the original, but not an interrupted one', async () => {
    const v = new FakeMedia()
    const a = new FakeMedia()
    const refused = new DOMException('gesture required', 'NotAllowedError')
    a.play.mockImplementationOnce(() => Promise.reject(refused))
    a.play.mockImplementationOnce(() => Promise.reject(new DOMException('interrupted', 'AbortError')))
    const onPlayRejected = vi.fn()
    attachTrackSync(asMedia(v), asMedia(a), { onPlayRejected })
    v.paused = false
    v.fire('playing')
    v.fire('timeupdate')
    await Promise.resolve()
    await Promise.resolve()
    expect(onPlayRejected).toHaveBeenCalledTimes(1)
    expect(onPlayRejected).toHaveBeenCalledWith(refused)
  })
})
