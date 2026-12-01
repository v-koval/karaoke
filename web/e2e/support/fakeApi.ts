import type { Page, Route } from '@playwright/test'

// A small stateful stand-in for the Go API, enough for the editor → publish →
// player workflow. Shapes mirror internal/*/model.go. It records every
// request so tests can assert what the browser asked for. The package video
// is not intercepted: the player asks the (faked) authenticated
// /v1/packages/{id}/file-url/video/final.mp4 route for a signed URL and the
// video element loads it from e2e/support/storage-server.mjs on another
// origin (byte ranges, no cookies), because browsers do not reliably play
// intercepted media.

export const PRODUCTION = '5b7d0a52-0c2e-4c8f-9d3a-1f2e3d4c5b6a'
export const REV1 = '0e1d2c3b-4a59-4687-9a8b-7c6d5e4f3a21'
export const SOUNDFONT = '6a7b8c9d-0e1f-4a2b-8c3d-4e5f6a7b8c9d'
export const RENDER_JOB = '9f8e7d6c-5b4a-4392-8170-6f5e4d3c2b1a'
export const PREVIEW_JOB = '8e7d6c5b-4a39-4281-706f-5d4c3b2a190e'
export const PACKAGE = '7c6b5a49-3827-4615-8a4b-3c2d1e0f9a8b'
export type FakeAccompanimentMode = 'synth' | 'demucs_no_vocals'
const TRACK = 'd0f43cf6-fb6c-4f17-b5fd-366084c2a502'
const NOW = '2026-11-26T10:00:00Z'
const DURATION = 5000
export const SIGNED_VIDEO_URL = `http://127.0.0.1:${Number(process.env.E2E_STORAGE_PORT ?? 4180)}/storage/final.mp4?X-Amz-Signature=e2e`

const VIDEO_ROUTE = /^\/v1\/packages\/[^/]+\/files\/video\/final\.mp4$/
const hex = (n: number) => n.toString(16).padStart(12, '0')
const revisionId = (n: number) => (n === 1 ? REV1 : `00000000-0000-4000-8000-${hex(n)}`)

export function initialScore() {
  return {
    schema_version: 1, duration_ms: DURATION, ppq: 480, tempos: [{ time_ms: 0, bpm: 120 }],
    tracks: [{
      id: TRACK, name: 'Melody', kind: 'pitched', channel: 0, program: 0, volume: 100, pan: 64, muted: false,
      notes: [
        { id: '8b2c7048-23ef-45aa-9767-efabf17fbf55', pitch: 62, start_ms: 0, duration_ms: 500, velocity: 90 },
        { id: '1a2b3c4d-5e6f-4a1b-8c2d-3e4f5a6b7c8d', pitch: 64, start_ms: 1000, duration_ms: 500, velocity: 90 },
      ],
    }],
  }
}

export function initialLyrics() {
  return {
    schema_version: 1, duration_ms: DURATION, language: 'ru',
    lines: [
      {
        id: '219f3c3b-99b0-4970-a1ed-315f1630bb6b', text: 'Раз два', start_ms: 0, end_ms: 2500, confidence: 0.9,
        words: [
          { text: 'Раз', start_ms: 0, end_ms: 1000, confidence: 0.9 },
          { text: 'два', start_ms: 1500, end_ms: 2500, confidence: 0.9 },
        ],
      },
      {
        id: '319f3c3b-99b0-4970-a1ed-315f1630bb6c', text: 'три четыре', start_ms: 3000, end_ms: 4800, confidence: 0.9,
        words: [
          { text: 'три', start_ms: 3000, end_ms: 3800, confidence: 0.9 },
          { text: 'четыре', start_ms: 3900, end_ms: 4800, confidence: 0.9 },
        ],
      },
    ],
  }
}

interface Revision {
  id: string
  number: number
  version: number
  parent_id: string | null
  score: unknown
  lyrics: unknown
  visualizer: unknown
}

export class FakeApi {
  readonly requests: string[] = []
  /** Lifetime of the signed video URLs this fake hands out (the storage stand-in enforces it). */
  signedTtlMs = 10 * 60_000
  readonly signedUrls: string[] = []
  /** Identifies this test's URLs to the storage stand-in's /control endpoint. */
  readonly storageToken = Math.random().toString(36).slice(2)
  /** Delay before the signed video URL is answered (a slow API). */
  fileUrlDelayMs = 0
  readonly unexpected: string[] = []
  readonly renderBodies: unknown[] = []
  readonly previewBodies: unknown[] = []
  readonly previewSignedUrls: string[] = []
  readonly children: Array<{ parent: string; body: Record<string, unknown> }> = []
  private revisions: Revision[] = [{
    id: REV1, number: 1, version: 1, parent_id: null, score: initialScore(), lyrics: initialLyrics(),
    visualizer: { schema_version: 1, theme: 'dark', background: '#000000', foreground: '#FFFFFF', show_wave: true },
  }]
  private status = 'needs_editing'
  private job: Record<string, unknown> | null = null
  private polls = 0
  private published: { revision: Revision; mode: FakeAccompanimentMode } | null = null
  private pendingMode: FakeAccompanimentMode = 'synth'

  async install(page: Page) {
    page.on('request', (req) => this.requests.push(req.url()))
    await page.route((url) => url.pathname.startsWith('/v1/') && !VIDEO_ROUTE.test(url.pathname), (route) => this.handle(route))
  }

  /** Starts with the initial revision already published (player-only tests). */
  publishInitial(mode: FakeAccompanimentMode = 'synth') {
    this.published = { revision: this.current(), mode }
    this.status = 'published'
  }

  private current() {
    return this.revisions[this.revisions.length - 1]
  }

  private production() {
    return {
      id: PRODUCTION, title: 'Тестовая песня', artist: 'E2E', language: 'ru', status: this.status, created_by: 'u1',
      source_id: '11111111-2222-4333-8444-555555555555', created_at: NOW, updated_at: NOW,
    }
  }

  private summary(r: Revision) {
    return {
      id: r.id, production_id: PRODUCTION, number: r.number, version: r.version, parent_id: r.parent_id,
      base_version: r.parent_id ? r.version - 1 : null, change_summary: '', created_by: 'u1', created_at: NOW,
      current: r === this.current(), published: this.published?.revision === r,
    }
  }

  private packageBody(withManifest: boolean) {
    const published = this.published!
    const rev = published.revision
    const mode = published.mode
    const pkg: Record<string, unknown> = {
      id: PACKAGE, production_id: PRODUCTION, revision_id: rev.id, version: 1, render_config_hash: 'c'.repeat(64),
      accompaniment_mode: mode, duration_ms: DURATION, created_by: 'u1', created_at: NOW,
      ...(mode === 'synth' ? { soundfont_id: SOUNDFONT } : {}),
    }
    if (withManifest) {
      const files = ['cover.jpg', 'audio/accompaniment.flac', 'audio/accompaniment.m4a', 'video/final.mp4', 'score/score.mid',
        'score/score.musicxml', 'lyrics/cues.vtt', 'lyrics/words.json', 'visualizer.json']
        .map((path) => ({ path, mime: 'application/octet-stream', size_bytes: 1, sha256: 'b'.repeat(64) }))
      const common = {
        package_id: PACKAGE, revision_id: rev.id, title: 'Тестовая песня', artist: 'E2E', language: 'ru',
        duration_ms: DURATION, files,
      }
      pkg.manifest = mode === 'synth'
        ? {
            ...common, format_version: 1,
            soundfont: { id: SOUNDFONT, version: '2.0', sha256: 'a'.repeat(64) },
            renderer_versions: { fluidsynth: '2.3.4', ffmpeg: '6.1', worker_format: '1' },
          }
        : {
            ...common, format_version: 2,
            accompaniment: {
              mode: 'demucs_no_vocals', demucs_model: 'htdemucs', mix_version: 'demucs-no-vocals-f32sum-alimiter-1db-v1',
              stems: {
                drums: { sha256: 'c'.repeat(64), size_bytes: 1 },
                bass: { sha256: 'd'.repeat(64), size_bytes: 1 },
                other: { sha256: 'e'.repeat(64), size_bytes: 1 },
              },
            },
            renderer_versions: { ffmpeg: '6.1', worker_format: '2', mix: 'demucs-no-vocals-f32sum-alimiter-1db-v1' },
          }
    }
    return pkg
  }

  private renderJob(status: string, progress: number, output: unknown = null, kind: 'render_package' | 'render_preview' = 'render_package') {
    return {
      id: kind === 'render_package' ? RENDER_JOB : PREVIEW_JOB,
      production_id: PRODUCTION, revision_id: this.current().id, kind, status, progress,
      attempts: 1, max_attempts: 3, available_at: NOW, lease_owner: null, lease_expires_at: null, heartbeat_at: null,
      warnings: null, error: null, output, created_at: NOW, updated_at: NOW, completed_at: null,
    }
  }

  private async handle(route: Route) {
    const req = route.request()
    const url = new URL(req.url())
    const method = req.method()
    const p = url.pathname
    const json = (status: number, body: unknown) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) })
    const notFound = () => json(404, { code: 'not_found', message: 'Not found' })

    if (p.includes('/source-url')) {
      this.unexpected.push(`${method} ${p}`)
      return notFound()
    }
    if (method === 'GET' && p === '/v1/auth/me') return json(200, { id: 'u1', email: 'editor@example.com', role: 'editor' })
    if (method === 'GET' && p === '/v1/productions') return json(200, { items: [this.production()] })
    if (method === 'GET' && p === `/v1/productions/${PRODUCTION}`) return json(200, this.production())
    if (method === 'GET' && p === `/v1/productions/${PRODUCTION}/revisions`) return json(200, { items: this.revisions.map((r) => this.summary(r)) })
    if (method === 'GET' && p === `/v1/productions/${PRODUCTION}/covers`) return json(200, { items: [] })
    if (method === 'GET' && p === '/v1/soundfonts') {
      return json(200, { items: [{ id: SOUNDFONT, name: 'GeneralUser', version: '2.0', license_text: 'test', sha256: 'a'.repeat(64), size_bytes: 10, created_by: 'u1', created_at: NOW }] })
    }
    const revMatch = /^\/v1\/revisions\/([^/]+)(\/children|\/render|\/previews)?$/.exec(p)
    if (revMatch) {
      const rev = this.revisions.find((r) => r.id === revMatch[1])
      if (!rev) return notFound()
      if (method === 'GET' && !revMatch[2]) return json(200, { ...this.summary(rev), score: rev.score, lyrics: rev.lyrics, visualizer: rev.visualizer })
      if (method === 'POST' && revMatch[2] === '/children') {
        const body = req.postDataJSON() as Record<string, unknown>
        this.children.push({ parent: rev.id, body })
        if (rev !== this.current() || body.base_version !== rev.version) {
          return json(409, { code: 'version_conflict', message: 'stale', current_version: this.current().version, current_revision_id: this.current().id })
        }
        const n = this.revisions.length + 1
        const child: Revision = { id: revisionId(n), number: n, version: rev.version + 1, parent_id: rev.id, score: body.score, lyrics: body.lyrics, visualizer: body.visualizer }
        this.revisions.push(child)
        return json(201, { ...this.summary(child), score: child.score, lyrics: child.lyrics, visualizer: child.visualizer })
      }
      if (method === 'POST' && revMatch[2] === '/previews') {
        const body = req.postDataJSON() as Record<string, unknown>
        this.previewBodies.push(body)
        const mode = body.accompaniment_mode
        if (mode !== 'synth' && mode !== 'demucs_no_vocals') return json(422, { code: 'invalid_accompaniment_mode', message: 'mode' })
        if (mode === 'synth' && body.soundfont_id !== SOUNDFONT) return json(422, { code: 'invalid_soundfont', message: 'sf' })
        if (mode === 'demucs_no_vocals' && Object.hasOwn(body, 'soundfont_id')) return json(422, { code: 'unexpected_soundfont', message: 'sf' })
        this.polls = 0
        this.job = this.renderJob('queued', 0, null, 'render_preview')
        return json(201, { job: { id: PREVIEW_JOB, status: 'queued', kind: 'render_preview' }, created: true })
      }
      if (method === 'POST' && revMatch[2] === '/render') {
        const body = req.postDataJSON() as Record<string, unknown>
        this.renderBodies.push(body)
        if (body.reviewed !== true) return json(422, { code: 'review_required', message: 'review' })
        const mode = body.accompaniment_mode
        if (mode !== 'synth' && mode !== 'demucs_no_vocals') return json(422, { code: 'invalid_accompaniment_mode', message: 'mode' })
        if (mode === 'synth' && body.soundfont_id !== SOUNDFONT) return json(422, { code: 'invalid_soundfont', message: 'sf' })
        if (mode === 'demucs_no_vocals' && Object.hasOwn(body, 'soundfont_id')) return json(422, { code: 'unexpected_soundfont', message: 'sf' })
        if (rev !== this.current()) return json(409, { code: 'stale_revision', message: 'stale' })
        this.pendingMode = mode
        this.status = 'rendering'
        this.polls = 0
        this.job = this.renderJob('queued', 0)
        return json(202, { job: { id: RENDER_JOB, production_id: PRODUCTION, revision_id: rev.id, kind: 'render_package', status: 'queued', input_hash: 'i', created_at: NOW }, package: null, created: true, render_config_hash: 'c'.repeat(64) })
      }
    }
    if (method === 'GET' && p === `/v1/jobs/${PREVIEW_JOB}/preview-url`) {
      if (this.job?.kind !== 'render_preview' || this.job.status !== 'succeeded') return json(409, { code: 'preview_not_ready', message: 'wait' })
      const expires = Date.now() + this.signedTtlMs
      const url = `${SIGNED_VIDEO_URL}&exp=${expires}&n=0&t=${this.storageToken}`
      this.previewSignedUrls.push(url)
      return json(200, { url, expires_at: new Date(expires).toISOString() })
    }
    if (method === 'GET' && p === '/v1/jobs') {
      if (!this.job) return json(200, { items: [] })
      this.polls++
      const kind = this.job.kind === 'render_preview' ? 'render_preview' : 'render_package'
      if (this.polls === 1) this.job = this.renderJob('leased', 50, null, kind)
      else if (kind === 'render_preview') {
        this.job = this.renderJob('succeeded', 100, { preview_ready: true }, kind)
      } else if (!this.published) {
        this.published = { revision: this.current(), mode: this.pendingMode }
        this.status = 'published'
        this.job = this.renderJob('succeeded', 100, { published_package_id: PACKAGE })
      }
      return json(200, { items: [this.job] })
    }
    if (method === 'GET' && p === `/v1/productions/${PRODUCTION}/packages`) return json(200, { items: this.published ? [this.packageBody(false)] : [] })
    if (this.published && method === 'GET' && p === `/v1/packages/${PACKAGE}`) return json(200, this.packageBody(true))
    if (this.published && method === 'GET' && p === `/v1/packages/${PACKAGE}/files/lyrics/words.json`) return json(200, this.published.revision.lyrics)
    if (this.published && method === 'GET' && p === `/v1/packages/${PACKAGE}/file-url/video/final.mp4`) {
      if (this.fileUrlDelayMs > 0) await new Promise((r) => setTimeout(r, this.fileUrlDelayMs))
      const expires = Date.now() + this.signedTtlMs
      const url = `${SIGNED_VIDEO_URL}&exp=${expires}&n=${this.signedUrls.length + 1}&t=${this.storageToken}`
      this.signedUrls.push(url)
      return json(200, { url, expires_at: new Date(expires).toISOString() })
    }

    this.unexpected.push(`${method} ${p}`)
    return notFound()
  }
}
