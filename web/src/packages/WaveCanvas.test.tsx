import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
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
})
