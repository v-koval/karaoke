import { useEffect, useRef, type ReactElement } from 'react'
import type { TrackChoice, WaveMode } from './playerPrefs'
import { frameSamples, waveBand, type Waves } from './waves'

const OPACITY: Record<Exclude<WaveMode, 'off'>, string> = { normal: '1', pale: '0.35' }

type Props = { waves: Waves; track: TrackChoice; ms: number; mode: WaveMode; video: HTMLVideoElement | null }

/**
 * The wave over the visualizer video, drawn where the burned-in FFmpeg
 * `showwaves` line used to be (a centred line, like its `cline` mode).
 */
export function WaveCanvas({ waves, track, ms, mode, video }: Props): ReactElement | null {
  const ref = useRef<HTMLCanvasElement>(null)

  useEffect(() => {
    const canvas = ref.current
    if (!canvas) return
    const ctx = canvas.getContext('2d')
    if (!ctx) return
    const dpr = window.devicePixelRatio || 1
    const box = { width: canvas.clientWidth, height: canvas.clientHeight }
    if (canvas.width !== Math.round(box.width * dpr) || canvas.height !== Math.round(box.height * dpr)) {
      canvas.width = Math.round(box.width * dpr)
      canvas.height = Math.round(box.height * dpr)
    }
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0)
    ctx.clearRect(0, 0, box.width, box.height)
    const band = waveBand(box, { width: video?.videoWidth ?? 0, height: video?.videoHeight ?? 0 })
    const samples = frameSamples(waves, track, ms)
    const mid = band.y + band.height / 2
    const step = samples.length > 1 ? band.width / (samples.length - 1) : 0
    ctx.fillStyle = waves.color
    ctx.beginPath()
    ctx.moveTo(band.x, mid)
    samples.forEach((s, i) => ctx.lineTo(band.x + i * step, mid - (Math.abs(s) / 127) * (band.height / 2)))
    for (let i = samples.length - 1; i >= 0; i--) ctx.lineTo(band.x + i * step, mid + (Math.abs(samples[i]) / 127) * (band.height / 2))
    ctx.closePath()
    ctx.fill()
  }, [waves, track, ms, mode, video])

  if (mode === 'off') return null
  return <canvas ref={ref} className="karaoke-wave" data-testid="karaoke-wave" data-mode={mode} data-track={track} aria-hidden="true" style={{ opacity: OPACITY[mode] }} />
}
