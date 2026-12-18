import { act, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { stubCanvas } from '../editor/testCanvas'
import { WaveCanvas } from './WaveCanvas'
import type { Waves } from './waves'

const waves: Waves = { fps: 30, points: 2, frames: 1, color: '#F4F4F5', tracks: { accompaniment: new Int8Array([1, -1]) } }

describe('WaveCanvas', () => {
  it('renders nothing when off', () => {
    const { container } = render(<WaveCanvas waves={waves} track="accompaniment" ms={0} mode="off" video={null} />)
    expect(container.querySelector('canvas')).toBeNull()
  })

  it.each([
    ['normal', '1'],
    ['pale', '0.35'],
  ] as const)('renders the %s mode with its opacity', (mode, opacity) => {
    render(<WaveCanvas waves={waves} track="accompaniment" ms={0} mode={mode} video={null} />)
    const canvas = screen.getByTestId('karaoke-wave')
    expect(canvas.getAttribute('data-mode')).toBe(mode)
    expect((canvas as HTMLCanvasElement).style.opacity).toBe(opacity)
    expect(canvas.getAttribute('aria-hidden')).toBe('true')
  })

  describe('redraws', () => {
    afterEach(() => vi.unstubAllGlobals())

    it('when the canvas is resized', () => {
      let observed: ResizeObserverCallback | null = null
      const disconnect = vi.fn()
      vi.stubGlobal(
        'ResizeObserver',
        class {
          constructor(cb: ResizeObserverCallback) {
            observed = cb
          }
          observe() {}
          unobserve() {}
          disconnect = disconnect
        },
      )
      const getContext = stubCanvas()
      const view = render(<WaveCanvas waves={waves} track="accompaniment" ms={0} mode="normal" video={null} />)
      const draws = getContext.mock.calls.length
      expect(observed).not.toBeNull()
      act(() => observed!([], {} as ResizeObserver))
      expect(getContext.mock.calls.length).toBeGreaterThan(draws)
      view.unmount()
      expect(disconnect).toHaveBeenCalled()
    })

    it('on fullscreen changes and when the video size becomes known', () => {
      const getContext = stubCanvas()
      const video = document.createElement('video')
      render(<WaveCanvas waves={waves} track="accompaniment" ms={0} mode="normal" video={video} />)
      let draws = getContext.mock.calls.length
      act(() => {
        document.dispatchEvent(new Event('fullscreenchange'))
      })
      expect(getContext.mock.calls.length).toBeGreaterThan(draws)
      draws = getContext.mock.calls.length
      act(() => {
        video.dispatchEvent(new Event('loadedmetadata'))
      })
      expect(getContext.mock.calls.length).toBeGreaterThan(draws)
      draws = getContext.mock.calls.length
      act(() => {
        video.dispatchEvent(new Event('resize'))
      })
      expect(getContext.mock.calls.length).toBeGreaterThan(draws)
    })
  })
})
