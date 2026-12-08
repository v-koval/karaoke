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
import type { Job } from '../../src/api/jobs'
import type { Package, RenderResult } from '../../src/api/packages'
import type { Revision, RevisionSummary } from '../../src/api/revisions'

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

/**
 * What the Chromium pipeline published, shared with the later projects through
 * packages.json. Only public identifiers and timings: never passwords,
 * temporary passwords, signed URLs, challenges or nonces.
 */
export interface PublishedResult {
  fixture: string
  mode: AccompanimentMode
  language: 'ru' | 'en'
  productionId: string
  packageId: string
  /** The revision the package was rendered from (the production's current revision). */
  revisionId: string
  /** The package's SoundFont (synth only; null for separated packages). */
  soundfontId: string | null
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
  // Explicit fields only, so nothing else (credentials, signed URLs) can ride along.
  const record: PublishedResult = {
    fixture: r.fixture, mode: r.mode, language: r.language, productionId: r.productionId, packageId: r.packageId,
    revisionId: r.revisionId, soundfontId: r.soundfontId, durationMs: r.durationMs, word: r.word, stages: r.stages,
  }
  const all = readResults().filter((x) => x.fixture !== r.fixture || x.mode !== r.mode)
  writeFileSync(RESULTS, JSON.stringify([...all, record], null, 2))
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

/**
 * One staff API call with a signed-in staff request context (its session
 * cookie, plus the CSRF header on POST); any non-2xx status fails the test
 * with the response body.
 */
export async function staffApi<T>(request: APIRequestContext, method: 'GET' | 'POST', path: string, body?: unknown): Promise<T> {
  const response = method === 'GET'
    ? await request.get(path)
    : await request.post(path, { headers: await csrf(request), data: body })
  expect(response.status(), `${method} ${path}: ${await response.text()}`).toBeGreaterThanOrEqual(200)
  expect(response.status(), `${method} ${path}`).toBeLessThan(300)
  return response.status() === 204 ? undefined as T : await response.json() as T
}

/** Upper bound for one republication render (the caller may pass a shorter one). */
export const RENDER_TIMEOUT_MS = 15 * 60_000

/**
 * The package a render request published: at once when the configuration was
 * already published, otherwise by polling the render job through the staff
 * jobs list (the API has no single-job GET) until its output names the
 * package. A failed or cancelled job, a succeeded job without a published
 * package, or the timeout fails the test.
 */
export async function waitForPublishedPackage(request: APIRequestContext, render: RenderResult,
  timeoutMs = RENDER_TIMEOUT_MS): Promise<string> {
  if (render.package) return render.package.id
  expect(render.job, 'a render request answers a job or a package').not.toBeNull()
  const ref = render.job!
  const deadline = Date.now() + timeoutMs
  for (;;) {
    const { items } = await staffApi<{ items: Job[] }>(request, 'GET', `/v1/jobs?production_id=${encodeURIComponent(ref.production_id)}`)
    const job = items.find((j) => j.id === ref.id)
    expect(job, `render job ${ref.id} is listed`).toBeDefined()
    if (job!.status === 'succeeded') {
      const out = job!.output as { published_package_id?: unknown } | null
      if (typeof out?.published_package_id === 'string' && out.published_package_id) return out.published_package_id
      throw new Error(`render job ${ref.id} succeeded without output.published_package_id`)
    }
    if (job!.status === 'failed' || job!.status === 'cancelled') {
      throw new Error(`render job ${ref.id} ${job!.status}: ${JSON.stringify(job!.error)}`)
    }
    if (Date.now() > deadline) throw new Error(`render job ${ref.id} still ${job!.status} after ${timeoutMs} ms`)
    await new Promise((resolve) => setTimeout(resolve, 3000))
  }
}

/**
 * The recorded result brought up to the stack's actual state, so a rerun
 * after a partial republication (child revision created, render or
 * verification failed) still starts from the truth: the production's current
 * revision (what a new child must extend) and its latest published package
 * (what participants are served, with its SoundFont for synth).
 */
export async function resolvePublishedState(request: APIRequestContext, result: PublishedResult): Promise<PublishedResult> {
  const revisions = await staffApi<{ items: RevisionSummary[] }>(request, 'GET', `/v1/productions/${result.productionId}/revisions`)
  const current = revisions.items.filter((rev) => rev.current)
  expect(current, 'exactly one current revision').toHaveLength(1)
  const packages = await staffApi<{ items: Package[] }>(request, 'GET', `/v1/productions/${result.productionId}/packages`)
  expect(packages.items.length, 'the production has a published package').toBeGreaterThan(0)
  const latest = packages.items.reduce((a, b) => (b.version > a.version ? b : a))
  expect(latest.accompaniment_mode).toBe(result.mode)
  return {
    ...result,
    packageId: latest.id,
    revisionId: current[0].id,
    soundfontId: latest.accompaniment_mode === 'synth' ? latest.soundfont_id : null,
  }
}

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/

/**
 * Staff republication of a published result: a real child revision of its
 * (current) revision that only toggles the visualizer wave, rendered and
 * published in the same accompaniment mode (synth with the result's own
 * SoundFont; separated never sends one), then verified like the original.
 * Pass a result from resolvePublishedState: its revision must be current.
 */
export async function republishWithChangedVisualizer(request: APIRequestContext, result: PublishedResult,
  renderTimeoutMs = RENDER_TIMEOUT_MS): Promise<PublishedResult> {
  if (result.mode === 'synth') expect(result.soundfontId ?? '', 'synth republication needs the result SoundFont').toMatch(UUID)
  const revision = await staffApi<Revision>(request, 'GET', `/v1/revisions/${result.revisionId}`)
  expect(revision.current, 'republication extends the current revision').toBe(true)
  const child = await staffApi<Revision>(request, 'POST', `/v1/revisions/${revision.id}/children`, {
    base_version: revision.version,
    score: revision.score,
    lyrics: revision.lyrics,
    visualizer: { ...revision.visualizer, show_wave: !revision.visualizer.show_wave },
    change_summary: 'Participant acceptance: changed visualizer',
  })
  const body = result.mode === 'synth'
    ? { reviewed: true, allow_empty_score: true, accompaniment_mode: 'synth', soundfont_id: result.soundfontId }
    : { reviewed: true, allow_empty_score: false, accompaniment_mode: 'demucs_no_vocals' }
  const render = await staffApi<RenderResult>(request, 'POST', `/v1/revisions/${child.id}/render`, body)
  const packageId = await waitForPublishedPackage(request, render, renderTimeoutMs)
  expect(packageId).not.toBe(result.packageId)
  await verifyPackage(request, packageId, join(OUTPUT, packageId), {
    formatVersion: result.mode === 'synth' ? 1 : 2,
    mode: result.mode,
    picture: result.fixture.includes('video') ? 'source' : 'visualizer',
  })
  return { ...result, revisionId: child.id, packageId }
}
