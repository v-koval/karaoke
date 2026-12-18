import { execFileSync } from 'node:child_process'
import { existsSync, mkdirSync, statSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

// Generated media lives in an ignored directory and is never committed.
const here = path.dirname(fileURLToPath(import.meta.url))
export const OUTPUT_DIR = path.resolve(here, '..', '.output')
// The name is versioned with the encoding settings below (k1: a keyframe every
// second), so an older ignored file is never reused.
export const VIDEO_FIXTURE = path.join(OUTPUT_DIR, 'final-5s-k1.mp4')
export const FIXTURE_SECONDS = 5

/**
 * Generates a five-second 320x180 H.264 (yuv420p, baseline) + AAC MP4 with
 * FFmpeg: a test pattern and a sine tone, a keyframe every second, with the moov atom first so the
 * browser can start playback before the whole file is read. Set FFMPEG to use
 * a specific binary.
 */
export function ensureVideoFixture(): string {
  if (existsSync(VIDEO_FIXTURE) && statSync(VIDEO_FIXTURE).size > 0) return VIDEO_FIXTURE
  mkdirSync(OUTPUT_DIR, { recursive: true })
  const ffmpeg = process.env.FFMPEG || 'ffmpeg'
  const args = [
    '-hide_banner', '-loglevel', 'error', '-y',
    '-f', 'lavfi', '-i', `testsrc2=size=320x180:rate=25:duration=${FIXTURE_SECONDS}`,
    '-f', 'lavfi', '-i', `sine=frequency=440:sample_rate=44100:duration=${FIXTURE_SECONDS}`,
    // A keyframe every second: WebKit on Windows otherwise lands paused seeks on the first frame.
    '-c:v', 'libx264', '-profile:v', 'baseline', '-pix_fmt', 'yuv420p', '-g', '25', '-keyint_min', '25',
    '-c:a', 'aac', '-b:a', '96k', '-ac', '2',
    '-shortest', '-movflags', '+faststart',
    VIDEO_FIXTURE,
  ]
  try {
    execFileSync(ffmpeg, args, { stdio: ['ignore', 'inherit', 'inherit'] })
  } catch (err) {
    throw new Error(`E2E needs FFmpeg with libx264 and AAC to generate ${VIDEO_FIXTURE} (set FFMPEG to its path): ${String(err)}`)
  }
  return VIDEO_FIXTURE
}

// Audio-only original track of the same length, a different tone. PCM WAV:
// the Linux Playwright Firefox build cannot decode AAC in an audio element.
export const ORIGINAL_FIXTURE = path.join(OUTPUT_DIR, 'original-5s.wav')

/** Generates the five-second original-track fixture with FFmpeg (a 660 Hz sine, 16-bit PCM, mono). */
export function ensureOriginalFixture(): string {
  if (existsSync(ORIGINAL_FIXTURE) && statSync(ORIGINAL_FIXTURE).size > 0) return ORIGINAL_FIXTURE
  mkdirSync(OUTPUT_DIR, { recursive: true })
  const ffmpeg = process.env.FFMPEG || 'ffmpeg'
  const args = [
    '-hide_banner', '-loglevel', 'error', '-y',
    '-f', 'lavfi', '-i', `sine=frequency=660:sample_rate=44100:duration=${FIXTURE_SECONDS}`,
    '-c:a', 'pcm_s16le', '-ac', '1',
    ORIGINAL_FIXTURE,
  ]
  try {
    execFileSync(ffmpeg, args, { stdio: ['ignore', 'inherit', 'inherit'] })
  } catch (err) {
    throw new Error(`E2E needs FFmpeg to generate ${ORIGINAL_FIXTURE} (set FFMPEG to its path): ${String(err)}`)
  }
  return ORIGINAL_FIXTURE
}
