// Helpers for the real-stack acceptance (playwright.real.config.ts): a running
// API (serving this UI) + worker + PostgreSQL + MinIO. Nothing is mocked; the
// browser talks to the API and to MinIO through real signed redirects.
import { createHash } from 'node:crypto'
import { execFileSync } from 'node:child_process'
import { existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { expect, type APIRequestContext, type Page } from '@playwright/test'
import type { AccompanimentMode } from '../../src/accompaniment'

const here = dirname(fileURLToPath(import.meta.url))
export const WEB_ROOT = resolve(here, '..', '..')
export const OUTPUT = join(WEB_ROOT, 'e2e', '.output', 'real')
export const RESULTS = join(OUTPUT, 'packages.json')

function required(name: string): string {
  const v = process.env[name]
  if (!v) throw new Error(`${name} is required for the real-stack acceptance (see docs/operations.md)`)
  return v
}

export const real = {
  get email() {
    return required('KARAOKE_REAL_ADMIN_EMAIL')
  },
  get password() {
    return required('KARAOKE_REAL_ADMIN_PASSWORD')
  },
  get soundfont() {
    return required('KARAOKE_REAL_SOUNDFONT')
  },
  fixtures: process.env.KARAOKE_REAL_FIXTURES ?? join(WEB_ROOT, 'e2e', 'fixtures'),
  pipelineTimeoutMs: Number(process.env.KARAOKE_REAL_PIPELINE_TIMEOUT_MS ?? 40 * 60_000),
  ffprobe: process.env.FFPROBE ?? 'ffprobe',
}

export const SOUNDFONT_NAME = 'FluidR3_GM'

export interface PublishedResult {
  fixture: string
  mode: AccompanimentMode
  language: 'ru' | 'en'
  productionId: string
  packageId: string
  durationMs: number
  /** The first word of the first line after the boundary edit (null: no words recognized). */
  word: { text: string; startMs: number; endMs: number; oldEndMs: number } | null
  stages: string[][]
}

export function readResults(): PublishedResult[] {
  return existsSync(RESULTS) ? (JSON.parse(readFileSync(RESULTS, 'utf8')) as PublishedResult[]) : []
}

export function saveResult(r: PublishedResult) {
  mkdirSync(OUTPUT, { recursive: true })
  const all = readResults().filter((x) => x.fixture !== r.fixture || x.mode !== r.mode)
  writeFileSync(RESULTS, JSON.stringify([...all, r], null, 2))
}

export function watchErrors(page: Page) {
  const errors: string[] = []
  page.on('pageerror', (err) => errors.push(`pageerror: ${err.message}`))
  page.on('console', (msg) => {
    if (msg.type() === 'error') errors.push(`console: ${msg.text()}`)
  })
  return errors
}

export async function apiLogin(request: APIRequestContext) {
  const res = await request.post('/v1/auth/login', { data: { email: real.email, password: real.password } })
  expect(res.status(), await res.text()).toBe(200)
}

async function csrf(request: APIRequestContext): Promise<Record<string, string>> {
  const state = await request.storageState()
  const token = state.cookies.find((c) => c.name === 'karaoke_csrf')?.value ?? ''
  return { 'X-CSRF-Token': token }
}

/** Imports the SoundFont through the admin API unless its SHA-256 is already stored. */
export async function ensureSoundFont(request: APIRequestContext): Promise<{ id: string; sha256: string }> {
  const bytes = readFileSync(real.soundfont)
  const sha256 = createHash('sha256').update(bytes).digest('hex')
  const list = (await (await request.get('/v1/soundfonts')).json()) as { items: { id: string; sha256: string }[] }
  const existing = list.items.find((s) => s.sha256 === sha256)
  if (existing) return existing
  const headers = await csrf(request)
  const ticketRes = await request.post('/v1/soundfonts/upload', {
    headers,
    data: {
      filename: 'FluidR3_GM.sf2',
      size: bytes.length,
      name: SOUNDFONT_NAME,
      version: '3.1-5.3 (Debian fluid-soundfont-gm)',
      license_text: 'MIT License. Copyright (c) Frank Wen. Debian package fluid-soundfont-gm 3.1-5.3.',
    },
  })
  expect(ticketRes.status(), await ticketRes.text()).toBe(201)
  const ticket = (await ticketRes.json()) as { key: string; method: string; url: string; headers: Record<string, string> }
  const put = await fetch(ticket.url, { method: ticket.method, headers: ticket.headers, body: bytes })
  expect(put.status).toBe(200)
  const done = await request.post('/v1/soundfonts/complete', { headers, data: { key: ticket.key }, timeout: 120_000 })
  expect(done.status(), await done.text()).toBe(201)
  return ((await done.json()) as { soundfont: { id: string; sha256: string } }).soundfont
}

export interface ManifestFile {
  path: string
  mime: string
  size_bytes: number
  sha256: string
}

export interface PackageExpectation {
  formatVersion: 1 | 2
  mode: AccompanimentMode
  picture: 'visualizer' | 'source'
}

interface VerifiedManifest {
  format_version: 1 | 2
  package_id: string
  revision_id: string
  duration_ms: number
  soundfont?: { id: string; version: string; sha256: string }
  accompaniment?: {
    mode: 'demucs_no_vocals'
    demucs_model: string
    mix_version: string
    stems: Record<'drums' | 'bass' | 'other', { sha256: string; size_bytes: number }>
  }
  renderer_versions: Record<string, string | undefined>
  files: ManifestFile[]
}

/**
 * Fetches every manifest-listed package file through the API's 302 to the
 * signed storage URL (another origin), checks size and SHA-256, and probes all
 * audio/video outputs. Format and accompaniment provenance are explicit: v1
 * requires its SoundFont; v2 requires public Demucs stem identities only.
 */
export async function verifyPackage(
  request: APIRequestContext,
  packageId: string,
  outDir: string,
  expected: PackageExpectation,
): Promise<VerifiedManifest> {
  const pkg = (await (await request.get(`/v1/packages/${packageId}`)).json()) as {
    duration_ms: number
    accompaniment_mode: AccompanimentMode
    soundfont_id?: string
    manifest: VerifiedManifest
  }
  const m = pkg.manifest
  expect(pkg.accompaniment_mode).toBe(expected.mode)
  expect(m.format_version).toBe(expected.formatVersion)
  expect(m.package_id).toBe(packageId)
  expect(pkg.duration_ms).toBe(m.duration_ms)
  expect(m.files).toHaveLength(9)
  expect(m.files.map((f) => f.path).sort()).toEqual(
    ['audio/accompaniment.flac', 'audio/accompaniment.m4a', 'cover.jpg', 'lyrics/cues.vtt', 'lyrics/words.json', 'score/score.mid',
      'score/score.musicxml', 'video/final.mp4', 'visualizer.json'].sort(),
  )
  if (expected.formatVersion === 1) {
    expect(expected.mode).toBe('synth')
    expect(m.soundfont).toBeDefined()
    expect(m.accompaniment).toBeUndefined()
    expect(pkg.soundfont_id).toBe(m.soundfont!.id)
    expect(m.renderer_versions.worker_format).toBe('1')
    expect(m.renderer_versions.fluidsynth).toBeTruthy()
  } else {
    expect(expected.mode).toBe('demucs_no_vocals')
    expect(m.soundfont).toBeUndefined()
    expect(pkg.soundfont_id).toBeUndefined()
    expect(m.accompaniment).toBeDefined()
    expect(Object.keys(m).sort()).toEqual(
      ['format_version', 'package_id', 'revision_id', 'title', 'artist', 'language', 'duration_ms', 'accompaniment',
        'renderer_versions', 'files'].sort(),
    )
    expect(Object.keys(m.accompaniment!).sort()).toEqual(['demucs_model', 'mix_version', 'mode', 'stems'])
    expect(m.accompaniment!.mode).toBe('demucs_no_vocals')
    expect(m.accompaniment!.demucs_model).toBe('htdemucs')
    expect(m.accompaniment!.mix_version).toBe('demucs-no-vocals-f32sum-alimiter-1db-v1')
    expect(Object.keys(m.accompaniment!.stems).sort()).toEqual(['bass', 'drums', 'other'])
    for (const stem of Object.values(m.accompaniment!.stems)) {
      expect(Object.keys(stem).sort()).toEqual(['sha256', 'size_bytes'])
      expect(stem.sha256).toMatch(/^[0-9a-f]{64}$/)
      expect(stem.size_bytes).toBeGreaterThan(0)
    }
    expect(m.renderer_versions.worker_format).toBe('2')
    expect(m.renderer_versions.mix).toBe(m.accompaniment!.mix_version)
    expect(m.renderer_versions.fluidsynth).toBeUndefined()
    const serialized = JSON.stringify(m)
    expect(serialized).not.toContain('storage_key')
    expect(serialized).not.toContain('soundfont')
    expect(serialized).not.toContain('"vocals":')
    expect(serialized).not.toContain('/working/')
  }
  mkdirSync(outDir, { recursive: true })
  const apiOrigin = new URL((await request.get('/healthz')).url()).origin
  for (const f of m.files) {
    const redirect = await request.get(`/v1/packages/${packageId}/files/${f.path}`, { maxRedirects: 0 })
    expect(redirect.status(), f.path).toBe(302)
    const location = redirect.headers()['location']
    expect(new URL(location).origin).not.toBe(apiOrigin) // signed object-storage URL
    const body = Buffer.from(await (await fetch(location)).arrayBuffer())
    expect(body.length, f.path).toBe(f.size_bytes)
    expect(createHash('sha256').update(body).digest('hex'), f.path).toBe(f.sha256)
    const file = join(outDir, f.path.replaceAll('/', '_'))
    writeFileSync(file, body)
  }
  const probe = (file: string) => JSON.parse(
    execFileSync(real.ffprobe, ['-v', 'error', '-show_streams', '-show_format', '-of', 'json', join(outDir, file)], {
      encoding: 'utf8',
    }),
  ) as {
    streams: { codec_type: string; codec_name: string; width?: number; height?: number; duration?: string }[]
    format: { duration: string }
  }
  const final = probe('video_final.mp4')
  expect(final.streams.map((s) => `${s.codec_type}:${s.codec_name}`).sort()).toEqual(['audio:aac', 'video:h264'])
  expect(Math.abs(Number(final.format.duration) * 1000 - m.duration_ms)).toBeLessThanOrEqual(100)
  const video = final.streams.find((s) => s.codec_type === 'video')!
  expect([video.width, video.height]).toEqual(expected.picture === 'source' ? [640, 360] : [1280, 720])
  for (const [file, codec] of [['audio_accompaniment.flac', 'flac'], ['audio_accompaniment.m4a', 'aac']] as const) {
    const audio = probe(file)
    expect(audio.streams.map((s) => s.codec_name)).toEqual([codec])
    expect(Math.abs(Number(audio.format.duration) * 1000 - m.duration_ms)).toBeLessThanOrEqual(100)
  }
  return m
}
