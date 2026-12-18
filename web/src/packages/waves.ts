import type { TrackChoice } from './playerPrefs'

/** Parsed visualizer/waves.json: per-frame int8 waveform samples of each track. */
export type Waves = {
  fps: number
  points: number
  frames: number
  color: string
  tracks: { accompaniment: Int8Array; original?: Int8Array }
}

const COLOR = /^#[0-9A-Fa-f]{6}$/

function decode(value: unknown, length: number): Int8Array | null {
  if (typeof value !== 'string') return null
  let binary: string
  try {
    binary = atob(value)
  } catch {
    return null
  }
  if (binary.length !== length) return null
  const out = new Int8Array(length)
  for (let i = 0; i < length; i++) out[i] = (binary.charCodeAt(i) << 24) >> 24
  return out
}

/** Validates a waves.json document; null if unusable (the wave is then not drawn). */
export function parseWaves(data: unknown): Waves | null {
  if (!data || typeof data !== 'object') return null
  const d = data as Record<string, unknown>
  const { fps, points, frames, color, tracks } = d
  if (d.version !== 1 || !Number.isInteger(fps) || !Number.isInteger(points) || !Number.isInteger(frames)) return null
  if ((fps as number) <= 0 || (points as number) <= 0 || (frames as number) <= 0) return null
  if (typeof color !== 'string' || !COLOR.test(color) || !tracks || typeof tracks !== 'object') return null
  const t = tracks as Record<string, unknown>
  const length = (frames as number) * (points as number)
  const accompaniment = decode(t.accompaniment, length)
  if (!accompaniment) return null
  let original: Int8Array | undefined
  if (t.original !== undefined) {
    const decoded = decode(t.original, length)
    if (!decoded) return null
    original = decoded
  }
  return { fps: fps as number, points: points as number, frames: frames as number, color, tracks: { accompaniment, original } }
}

/** The samples of the frame playing at ms for the track (the backing track if the original is absent). */
export function frameSamples(waves: Waves, track: TrackChoice, ms: number): Int8Array {
  const data = (track === 'original' && waves.tracks.original) || waves.tracks.accompaniment
  const frame = Math.min(waves.frames - 1, Math.max(0, Math.floor((ms / 1000) * waves.fps)))
  return data.subarray(frame * waves.points, (frame + 1) * waves.points)
}

type Size = { width: number; height: number }
export type Rect = { x: number; y: number; width: number; height: number }

/** Reference geometry of the former burned-in wave in the 1280x720 visualizer frame. */
const FRAME_H = 720
const BAND_H = 200
const BAND_BOTTOM = 60

/** Where the wave band lies in a box showing the video "contain"-fitted. */
export function waveBand(box: Size, video: Size): Rect {
  let content: Rect = { x: 0, y: 0, width: box.width, height: box.height }
  if (video.width > 0 && video.height > 0) {
    const scale = Math.min(box.width / video.width, box.height / video.height)
    const width = video.width * scale
    const height = video.height * scale
    content = { x: (box.width - width) / 2, y: (box.height - height) / 2, width, height }
  }
  const k = content.height / FRAME_H
  return { x: content.x, y: content.y + (FRAME_H - BAND_BOTTOM - BAND_H) * k, width: content.width, height: BAND_H * k }
}
