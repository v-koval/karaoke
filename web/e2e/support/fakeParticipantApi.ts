import { createHash, randomBytes, randomUUID } from 'node:crypto'
import type { BrowserContext, Route } from '@playwright/test'
import type { AccompanimentMode } from '../../src/accompaniment'
import type { CatalogItem, PlayerDescriptor } from '../../src/api/catalog'
import type { RegistrationChallenge, User } from '../../src/api/identity'
import type { HistoryItem } from '../../src/api/library'
import type { ParticipantAccount } from '../../src/api/participants'

// A stateful stand-in for the participant side of the Go API: identity
// (internal/identity, internal/auth), the latest-package catalog
// (internal/catalog) and the private library (internal/library). It is
// separate from the editor-specific fakeApi.ts. Response shapes, status codes
// and problem codes mirror the handlers; the browser state it relies on
// (sessions) is held per browser context, because Playwright request
// interception does not reliably expose the Cookie header on every engine.
// The session and CSRF cookies are still written into the context, so the
// app reads the real karaoke_csrf cookie and the fake checks X-CSRF-Token.
//
// Media: the player descriptor's video URL points at the range-serving
// storage stand-in (storage-server.mjs) on another origin and is never
// intercepted; the words URL points at the same origin and is answered here
// with test CORS headers (it is JSON, which every engine accepts from
// interception).

export const STORAGE_ORIGIN = `http://127.0.0.1:${Number(process.env.E2E_STORAGE_PORT ?? 4180)}`
export const DIFFICULTY = 18
export const ADMIN_EMAIL = 'admin@example.test'
export const ADMIN_PASSWORD = 'Admin-Password-01'
export const EDITOR_EMAIL = 'editor@example.test'
export const EDITOR_PASSWORD = 'Editor-Password-01'
export const PARTICIPANT_PASSWORD = 'Participant-Pass-01'
export const STAR = '5b7d0a52-0c2e-4c8f-9d3a-1f2e3d4c5b6a'
export const NIGHT_CITY = '6c8e1b63-1d3f-4d9a-8e4b-2a3f4e5d6c7b'
const SIGNED_TTL_MS = 10 * 60_000
const DURATION_MS = 5000

/** Staff package routes, sources, revisions, manifests, stems, SoundFonts and ZIP downloads. */
export const FORBIDDEN_PARTICIPANT_PATH = /\/v1\/packages|source|revision|manifest|stems?\b|soundfont|\.zip|download/i

type Role = User['role']
type Language = CatalogItem['language']

interface FakeUser {
  id: string
  email: string
  role: Role
  password: string
  active: boolean
  must_change_password: boolean
  created_at: string
  favorites: Map<string, number>
  history: Map<string, number>
}

interface Production {
  id: string
  title: string
  artist: string
  language: Language
  mode: AccompanimentMode
  packages: Array<{ id: string; published_at: string; firstWord: string }>
}

interface Session {
  token: string
  csrf: string
  userId: string
}

export interface IssuedChallenge extends RegistrationChallenge {
  consumed: boolean
}

export interface RegistrationAttempt {
  challenge_id: string
  challenge: string
  nonce: string
  status: number
}

/** Mirrors identity.VerifySolution: canonical decimal nonce whose SHA-256 has at least `difficulty` leading zero bits. */
export function isCanonicalNonce(challenge: string, nonce: string, difficulty: number): boolean {
  if (!/^[0-9a-f]{32,}$/.test(challenge) || !/^(0|[1-9][0-9]*)$/.test(nonce)) return false
  const sum = createHash('sha256').update(`${challenge}:${nonce}`, 'utf8').digest()
  let bits = 0
  for (const byte of sum) {
    if (byte === 0) {
      bits += 8
      continue
    }
    bits += Math.clz32(byte) - 24
    break
  }
  return bits >= difficulty
}

function lyrics(firstWord: string) {
  return {
    schema_version: 1, duration_ms: DURATION_MS, language: 'ru',
    lines: [
      {
        id: '219f3c3b-99b0-4970-a1ed-315f1630bb6b', text: `${firstWord} два`, start_ms: 0, end_ms: 2500, confidence: 0.9,
        words: [
          { text: firstWord, start_ms: 0, end_ms: 1000, confidence: 0.9 },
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

// Thirty published productions: more than one 24-item cursor page.
const SEED: Array<[string, string, Language, AccompanimentMode]> = [
  ['Тестовая песня', 'E2E', 'ru', 'synth'],
  ['Ночной город', 'Северный ветер', 'ru', 'demucs_no_vocals'],
  ['Ночная смена', 'Ансамбль', 'ru', 'demucs_no_vocals'],
  ['Midnight Train', 'Ночные огни', 'en', 'synth'],
  ['Night Drive', 'Ночной экспресс', 'en', 'demucs_no_vocals'],
  ['Дорога домой', 'Ночлег', 'ru', 'synth'],
  ['Ночь над рекой', 'Берег', 'ru', 'demucs_no_vocals'],
]
const FILLER_ARTISTS = ['Алиса', 'Борис', 'Вера', 'Глеб', 'Дина']

function uuidFor(n: number): string {
  return `00000000-0000-4000-8000-${n.toString(16).padStart(12, '0')}`
}

function cursorOf(value: unknown): string {
  return Buffer.from(JSON.stringify(value)).toString('base64url')
}

function parseCursor(raw: string): { f: string; after: string } | null {
  try {
    const parsed = JSON.parse(Buffer.from(raw, 'base64url').toString('utf8')) as { f?: unknown; after?: unknown }
    return typeof parsed.f === 'string' && typeof parsed.after === 'string' ? { f: parsed.f, after: parsed.after } : null
  } catch {
    return null
  }
}

export interface CatalogFilter {
  q?: string
  language?: '' | Language
  accompaniment_mode?: '' | AccompanimentMode
  sort?: 'newest' | 'title' | 'artist'
}

export class FakeParticipantApi {
  /** Every request the browser made (all origins), in order. */
  readonly browserRequests: string[] = []
  /** Every /v1 request the fake answered, as "METHOD /path". */
  readonly handled: string[] = []
  readonly unexpected: string[] = []
  readonly challenges: IssuedChallenge[] = []
  readonly registrations: RegistrationAttempt[] = []
  readonly loginStatuses: Array<{ email: string; status: number; code?: string }> = []
  readonly resets: Array<{ id: string; status: number }> = []
  readonly playerDescriptors: Array<{ production_id: string; package_id: string; words_url: string }> = []
  readonly wordsRequests: Array<{ package_id: string; origin: string | null }> = []
  private readonly bodies: Array<{ line: string; body: string }> = []
  private readonly users: FakeUser[] = []
  private readonly productions: Production[] = []
  private readonly sessions = new Map<string, Session>()
  private readonly contextSessions = new Map<BrowserContext, string>()
  private readonly catalogUrls: URL[] = []
  private participantLists: ParticipantAccount[][] = []
  private clock = Date.parse('2026-12-01T12:00:00Z')
  private challengeRateLimit: number | null = null
  private expireChallenge = false
  private failHistory = false
  private nextId = 1

  constructor() {
    this.addUser(ADMIN_EMAIL, ADMIN_PASSWORD, 'admin', '2026-11-01T09:00:00Z')
    this.addUser(EDITOR_EMAIL, EDITOR_PASSWORD, 'editor', '2026-11-02T09:00:00Z')
    const base = Date.parse('2026-11-01T00:00:00Z')
    const total = 30
    for (let i = 0; i < total; i++) {
      const seeded = SEED[i]
      const [title, artist, language, mode] = seeded ?? [
        `Песня ${String(i + 1).padStart(2, '0')}`, FILLER_ARTISTS[i % FILLER_ARTISTS.length], i % 3 === 0 ? 'en' : 'ru',
        i % 2 === 0 ? 'synth' : 'demucs_no_vocals',
      ]
      const id = i === 0 ? STAR : i === 1 ? NIGHT_CITY : uuidFor(0x100 + i)
      // Publication times are distinct and unrelated to the seed order; the
      // test song is the newest, so it is on the first page.
      const published = new Date(base + (i === 0 ? total : (i * 7) % total) * 3_600_000).toISOString()
      this.productions.push({ id, title, artist, language, mode, packages: [{ id: randomUUID(), published_at: published, firstWord: 'Раз' }] })
    }
  }

  // ---- state helpers for tests ------------------------------------------------

  private now(): number {
    this.clock += 1000
    return this.clock
  }

  private addUser(email: string, password: string, role: Role, createdAt: string): FakeUser {
    const user: FakeUser = {
      id: uuidFor(this.nextId++), email, role, password, active: true, must_change_password: false,
      created_at: createdAt, favorites: new Map(), history: new Map(),
    }
    this.users.push(user)
    return user
  }

  /** Creates an active participant, optionally with a library (lists are newest first). */
  seedParticipant(email: string, password: string, opts: { createdAt?: string; favorites?: string[]; history?: string[] } = {}): string {
    const user = this.addUser(email, password, 'participant', opts.createdAt ?? new Date(this.now()).toISOString())
    for (const id of [...(opts.favorites ?? [])].reverse()) user.favorites.set(id, this.now())
    for (const id of [...(opts.history ?? [])].reverse()) user.history.set(id, this.now())
    return user.id
  }

  userByEmail(email: string) {
    const u = this.users.find((x) => x.email === email)
    return u && { id: u.id, email: u.email, role: u.role, active: u.active, must_change_password: u.must_change_password }
  }

  sessionsOf(email: string): number {
    const u = this.users.find((x) => x.email === email)
    return [...this.sessions.values()].filter((s) => s.userId === u?.id).length
  }

  favoritesOf(email: string): string[] {
    return this.newestFirst(this.users.find((u) => u.email === email)!.favorites)
  }

  historyOf(email: string): string[] {
    return this.newestFirst(this.users.find((u) => u.email === email)!.history)
  }

  productionIds(): string[] {
    return this.productions.map((p) => p.id)
  }

  productionCount(): number {
    return this.productions.length
  }

  titleOf(id: string): string {
    return this.productions.find((p) => p.id === id)!.title
  }

  latestPackage(productionId: string): string {
    return this.latest(this.productions.find((p) => p.id === productionId)!).id
  }

  /** Publishes a new latest package (v1 -> v2) of the production with different words. */
  republish(productionId: string): string {
    const production = this.productions.find((p) => p.id === productionId)!
    const pkg = { id: randomUUID(), published_at: new Date(this.now()).toISOString(), firstWord: 'Снова' }
    production.packages.push(pkg)
    return pkg.id
  }

  /** As an administrator's reset: temporary password, forced change, every session revoked. */
  adminResetPassword(email: string, temporary: string) {
    const user = this.users.find((u) => u.email === email)!
    user.password = temporary
    user.must_change_password = true
    this.revokeSessions(user.id)
  }

  failNextHistoryOpen() {
    this.failHistory = true
  }

  rateLimitNextChallenge(retryAfterSeconds: number) {
    this.challengeRateLimit = retryAfterSeconds
  }

  /** The next issued challenge expires before the browser submits it. */
  expireNextChallenge() {
    this.expireChallenge = true
  }

  /** The query of every GET /v1/catalog, in order. */
  catalogQueries(): URLSearchParams[] {
    return this.catalogUrls.map((u) => u.searchParams)
  }

  lastParticipantList(): ParticipantAccount[] {
    return this.participantLists.at(-1) ?? []
  }

  /** Request lines ("METHOD /path") whose body contained the text. */
  requestBodiesContaining(text: string): string[] {
    return this.bodies.filter((b) => b.body.includes(text)).map((b) => b.line)
  }

  /** Titles the catalog must show for a filter (all pages). */
  expectedTitles(filter: CatalogFilter): string[] {
    return this.filtered(filter).map((p) => p.title)
  }

  // ---- installation -------------------------------------------------------------

  async install(context: BrowserContext) {
    context.on('request', (req) => this.browserRequests.push(req.url()))
    await context.route((url) => url.pathname.startsWith('/v1/') && url.origin !== STORAGE_ORIGIN, (route) => this.handle(context, route))
    await context.route((url) => url.origin === STORAGE_ORIGIN && url.pathname.startsWith('/words/'), (route) => this.words(route))
  }

  // ---- projections ----------------------------------------------------------------

  private newestFirst(map: Map<string, number>): string[] {
    return [...map.entries()].sort((a, b) => b[1] - a[1] || (a[0] < b[0] ? 1 : -1)).map(([id]) => id)
  }

  private latest(p: Production) {
    return p.packages[p.packages.length - 1]
  }

  private item(p: Production, user: FakeUser): CatalogItem {
    return {
      production_id: p.id, title: p.title, artist: p.artist, language: p.language, duration_ms: DURATION_MS,
      accompaniment_mode: p.mode, published_at: this.latest(p).published_at, is_favorite: user.favorites.has(p.id),
    }
  }

  private filtered(filter: CatalogFilter): Production[] {
    const q = (filter.q ?? '').trim().toLowerCase()
    const rows = this.productions.filter((p) =>
      (!q || p.title.toLowerCase().includes(q) || p.artist.toLowerCase().includes(q)) &&
      (!filter.language || p.language === filter.language) &&
      (!filter.accompaniment_mode || p.mode === filter.accompaniment_mode))
    const cmp = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0)
    switch (filter.sort ?? 'newest') {
      case 'title':
        return rows.sort((a, b) => cmp(a.title.toLowerCase(), b.title.toLowerCase()) || cmp(a.id, b.id))
      case 'artist':
        return rows.sort((a, b) => cmp(a.artist.toLowerCase(), b.artist.toLowerCase()) || cmp(a.title.toLowerCase(), b.title.toLowerCase()) || cmp(a.id, b.id))
      default:
        return rows.sort((a, b) => cmp(this.latest(b).published_at, this.latest(a).published_at) || cmp(b.id, a.id))
    }
  }

  private revokeSessions(userId: string) {
    for (const [token, s] of this.sessions) if (s.userId === userId) this.sessions.delete(token)
  }

  private async startSession(context: BrowserContext, user: FakeUser, url: string) {
    const session: Session = { token: randomBytes(16).toString('hex'), csrf: randomBytes(16).toString('hex'), userId: user.id }
    this.sessions.set(session.token, session)
    this.contextSessions.set(context, session.token)
    await context.addCookies([
      { name: 'karaoke_session', value: session.token, url, httpOnly: true, sameSite: 'Lax' },
      { name: 'karaoke_csrf', value: session.csrf, url, httpOnly: false, sameSite: 'Lax' },
    ])
  }

  private async endSession(context: BrowserContext) {
    const token = this.contextSessions.get(context)
    if (token) this.sessions.delete(token)
    this.contextSessions.delete(context)
    await context.clearCookies({ name: /^karaoke_(session|csrf)$/ })
  }

  private publicUser(u: FakeUser): User {
    return { id: u.id, email: u.email, role: u.role, must_change_password: u.must_change_password }
  }

  // ---- routes -------------------------------------------------------------------------

  private async words(route: Route) {
    const req = route.request()
    const url = new URL(req.url())
    const packageId = /^\/words\/([0-9a-f-]{36})\.json$/.exec(url.pathname)?.[1]
    const origin = await req.headerValue('origin')
    this.wordsRequests.push({ package_id: packageId ?? '', origin })
    const cors = { 'Access-Control-Allow-Origin': origin ?? '*', Vary: 'Origin', 'Cache-Control': 'no-store' }
    const pkg = this.productions.flatMap((p) => p.packages).find((p) => p.id === packageId)
    if (req.method() !== 'GET' || !pkg || Date.now() > Number(url.searchParams.get('exp'))) {
      return route.fulfill({ status: 403, headers: { ...cors, 'Content-Type': 'application/xml' }, body: '<Error><Code>AccessDenied</Code></Error>' })
    }
    return route.fulfill({ status: 200, headers: { ...cors, 'Content-Type': 'application/json' }, body: JSON.stringify(lyrics(pkg.firstWord)) })
  }

  private async handle(context: BrowserContext, route: Route) {
    const req = route.request()
    const url = new URL(req.url())
    const method = req.method()
    const p = url.pathname
    const line = `${method} ${p}`
    this.handled.push(line)
    const raw = req.postData() ?? ''
    if (raw) this.bodies.push({ line, body: raw })

    const json = (status: number, body: unknown, headers: Record<string, string> = {}) =>
      route.fulfill({ status, contentType: 'application/json', headers: { 'Cache-Control': 'no-store', ...headers }, body: JSON.stringify(body) })
    const empty = (status: number) => route.fulfill({ status, headers: { 'Cache-Control': 'no-store' }, body: '' })
    const problem = (status: number, code: string, message: string, headers: Record<string, string> = {}) =>
      json(status, { code, message }, headers)
    const body = (): Record<string, unknown> | null => {
      try {
        const parsed = JSON.parse(raw) as unknown
        return parsed && typeof parsed === 'object' && !Array.isArray(parsed) ? (parsed as Record<string, unknown>) : null
      } catch {
        return null
      }
    }
    const strict = (fields: string[]): Record<string, unknown> | null => {
      const b = body()
      return b && Object.keys(b).every((k) => fields.includes(k)) ? b : null
    }

    // Middleware (internal/auth): session from the context, CSRF, the password gate.
    const token = this.contextSessions.get(context)
    const session = token ? this.sessions.get(token) : undefined
    const user = session ? this.users.find((u) => u.id === session.userId) : undefined
    if (session && user && !user.active) {
      await this.endSession(context)
      return problem(403, 'account_disabled', 'Account disabled')
    }
    if (user) {
      const gateAllowed = (method === 'GET' && p === '/v1/auth/me') ||
        (method === 'POST' && (p === '/v1/auth/logout' || p === '/v1/auth/password/change'))
      if (user.must_change_password && !gateAllowed) return problem(403, 'password_change_required', 'Password change required')
      if (!['GET', 'HEAD', 'OPTIONS'].includes(method) && p !== '/v1/auth/login') {
        if ((await req.headerValue('x-csrf-token')) !== session!.csrf) return problem(403, 'csrf_failed', 'CSRF validation failed')
      }
    }
    const requireRole = async (...roles: Role[]): Promise<FakeUser | null> => {
      if (!user) {
        await problem(401, 'unauthenticated', 'Authentication required')
        return null
      }
      if (!roles.includes(user.role)) {
        await problem(403, 'forbidden', 'Insufficient permissions')
        return null
      }
      return user
    }
    const anyUser = () => requireRole('admin', 'editor', 'participant')

    // ---- internal/auth
    if (method === 'POST' && p === '/v1/auth/login') {
      const b = body()
      const email = typeof b?.email === 'string' ? b.email : ''
      const found = this.users.find((u) => u.email.toLowerCase() === email.toLowerCase())
      if (!found || found.password !== b?.password || !found.active) {
        this.loginStatuses.push({ email, status: 401, code: 'invalid_credentials' })
        return problem(401, 'invalid_credentials', 'Invalid email or password')
      }
      this.loginStatuses.push({ email, status: 200 })
      await this.startSession(context, found, url.origin)
      return json(200, this.publicUser(found))
    }
    if (method === 'GET' && p === '/v1/auth/me') {
      const u = await anyUser()
      return u && json(200, this.publicUser(u))
    }
    if (method === 'POST' && p === '/v1/auth/logout') {
      if (!(await anyUser())) return
      await this.endSession(context)
      return empty(204)
    }

    // ---- internal/identity
    if (method === 'POST' && p === '/v1/auth/register/challenge') {
      if (raw.trim() !== '') return problem(400, 'invalid_request', 'Invalid request body')
      if (this.challengeRateLimit !== null) {
        const retry = this.challengeRateLimit
        this.challengeRateLimit = null
        return problem(429, 'rate_limited', 'Too many challenge requests; try again later', { 'Retry-After': String(retry) })
      }
      const expired = this.expireChallenge
      this.expireChallenge = false
      const issued: IssuedChallenge = {
        challenge_id: randomUUID(), challenge: randomBytes(16).toString('hex'), difficulty: DIFFICULTY,
        expires_at: new Date(Date.now() + (expired ? -1000 : 5 * 60_000)).toISOString(), consumed: false,
      }
      this.challenges.push(issued)
      const { consumed: _consumed, ...wire } = issued
      return json(200, wire)
    }
    if (method === 'POST' && p === '/v1/auth/register') {
      const b = strict(['email', 'password', 'challenge_id', 'challenge', 'nonce'])
      if (!b) return problem(400, 'invalid_request', 'Invalid request body')
      const attempt: RegistrationAttempt = {
        challenge_id: String(b.challenge_id ?? ''), challenge: String(b.challenge ?? ''), nonce: String(b.nonce ?? ''), status: 0,
      }
      this.registrations.push(attempt)
      const reply = (status: number, code: string, message: string) => {
        attempt.status = status
        return problem(status, code, message)
      }
      const email = typeof b.email === 'string' ? b.email.trim() : ''
      if (!email.includes('@')) return reply(422, 'invalid_email', 'Invalid email address')
      const password = typeof b.password === 'string' ? b.password : ''
      if ([...password].length < 12 || [...password].length > 128) return reply(422, 'invalid_password', 'Password must contain 12-128 characters')
      const stored = this.challenges.find((c) => c.challenge_id === attempt.challenge_id)
      if (!stored || stored.consumed || stored.challenge !== attempt.challenge || Date.parse(stored.expires_at) <= Date.now() ||
        !isCanonicalNonce(attempt.challenge, attempt.nonce, stored.difficulty)) {
        if (stored && Date.parse(stored.expires_at) <= Date.now()) stored.consumed = true
        return reply(400, 'invalid_challenge', 'Invalid or expired registration challenge')
      }
      stored.consumed = true
      if (this.users.some((u) => u.email.toLowerCase() === email.toLowerCase())) return reply(409, 'registration_unavailable', 'Registration is unavailable')
      const created = this.addUser(email, password, 'participant', new Date(this.now()).toISOString())
      await this.startSession(context, created, url.origin)
      attempt.status = 201
      return json(201, this.publicUser(created))
    }
    if (method === 'POST' && p === '/v1/auth/password/change') {
      const u = await anyUser()
      if (!u) return
      const b = strict(['current_password', 'new_password'])
      if (!b) return problem(400, 'invalid_request', 'Invalid request body')
      if (b.current_password !== u.password) return problem(401, 'invalid_credentials', 'Invalid current password')
      const next = typeof b.new_password === 'string' ? b.new_password : ''
      if ([...next].length < 12 || [...next].length > 128) return problem(422, 'invalid_password', 'Password must contain 12-128 characters')
      u.password = next
      u.must_change_password = false
      this.revokeSessions(u.id)
      await this.startSession(context, u, url.origin)
      return json(200, this.publicUser(u))
    }
    if (p === '/v1/admin/participants' || p.startsWith('/v1/admin/participants/')) {
      const admin = await requireRole('admin')
      if (!admin) return
      if (method === 'GET' && p === '/v1/admin/participants') {
        const items: ParticipantAccount[] = this.users
          .filter((u) => u.role === 'participant')
          .sort((a, b) => (a.created_at < b.created_at ? 1 : a.created_at > b.created_at ? -1 : a.id < b.id ? 1 : -1))
          .map((u) => ({ id: u.id, email: u.email, active: u.active, must_change_password: u.must_change_password, created_at: u.created_at }))
        this.participantLists.push(items)
        return json(200, { items })
      }
      const m = /^\/v1\/admin\/participants\/([^/]+)(\/password-reset)?$/.exec(p)
      const target = m ? this.users.find((u) => u.id === m[1] && u.role === 'participant') : undefined
      if (m && method === 'PATCH' && !m[2]) {
        const b = strict(['active'])
        if (!b) return problem(400, 'invalid_request', 'Invalid request body')
        if (typeof b.active !== 'boolean') return problem(422, 'invalid_active', 'Active must be a boolean')
        if (!b.active && m[1] === admin.id) return problem(403, 'forbidden', 'Insufficient permissions')
        if (!target) return problem(404, 'not_found', 'Not found')
        target.active = b.active
        this.revokeSessions(target.id)
        return empty(204)
      }
      if (m && method === 'POST' && m[2]) {
        const b = strict(['new_temporary_password'])
        if (!b) return problem(400, 'invalid_request', 'Invalid request body')
        if (!target) return problem(404, 'not_found', 'Not found')
        const temporary = typeof b.new_temporary_password === 'string' ? b.new_temporary_password : ''
        if ([...temporary].length < 12 || [...temporary].length > 128) {
          this.resets.push({ id: target.id, status: 422 })
          return problem(422, 'invalid_password', 'Password must contain 12-128 characters')
        }
        target.password = temporary
        target.must_change_password = true
        this.revokeSessions(target.id)
        this.resets.push({ id: target.id, status: 200 })
        return json(200, { temporary_password: temporary })
      }
    }

    // ---- staff pages reached by editors/admins in these tests
    if (method === 'GET' && p === '/v1/productions') {
      if (!(await requireRole('admin', 'editor'))) return
      return json(200, { items: [] })
    }

    // ---- internal/catalog
    if (method === 'GET' && p === '/v1/catalog') {
      const u = await anyUser()
      if (!u) return
      this.catalogUrls.push(url)
      const qs = url.searchParams
      const language = qs.get('language') ?? ''
      const mode = qs.get('accompaniment_mode') ?? ''
      const sort = qs.get('sort') || 'newest'
      const limit = qs.has('limit') ? Number(qs.get('limit')) : 24
      if (!['', 'ru', 'en'].includes(language) || !['', 'synth', 'demucs_no_vocals'].includes(mode) ||
        !['newest', 'title', 'artist'].includes(sort) || !Number.isInteger(limit) || limit < 0 || limit > 100) {
        return problem(400, 'invalid_filter', 'Invalid catalog filters')
      }
      const filter: CatalogFilter = {
        q: qs.get('q') ?? '', language: language as CatalogFilter['language'],
        accompaniment_mode: mode as CatalogFilter['accompaniment_mode'], sort: sort as CatalogFilter['sort'],
      }
      const signature = JSON.stringify([filter.q!.trim().toLowerCase(), language, mode, sort])
      const rows = this.filtered(filter)
      let start = 0
      const rawCursor = qs.get('cursor')
      if (rawCursor) {
        const cursor = parseCursor(rawCursor)
        const index = cursor ? rows.findIndex((r) => r.id === cursor.after) : -1
        if (!cursor || cursor.f !== signature || index < 0) return problem(400, 'invalid_cursor', 'Invalid cursor')
        start = index + 1
      }
      const pageSize = limit || 24
      const pageRows = rows.slice(start, start + pageSize)
      const more = start + pageSize < rows.length
      return json(200, {
        items: pageRows.map((r) => this.item(r, u)),
        next_cursor: more ? cursorOf({ f: signature, after: pageRows[pageRows.length - 1].id }) : null,
      })
    }
    const player = /^\/v1\/catalog\/([^/]+)\/player$/.exec(p)
    if (method === 'GET' && player) {
      const u = await anyUser()
      if (!u) return
      if (url.search !== '') return problem(400, 'invalid_request', 'Invalid player request')
      const production = this.productions.find((x) => x.id === player[1])
      if (!production) return problem(404, 'not_found', 'Production not found')
      const pkg = this.latest(production)
      const expires = Date.now() + SIGNED_TTL_MS
      const sign = (base: string) => `${base}?X-Amz-Signature=e2e&pkg=${pkg.id}&exp=${expires}&t=${u.id}`
      const descriptor: PlayerDescriptor = {
        production_id: production.id, package_id: pkg.id, title: production.title, artist: production.artist,
        language: production.language, duration_ms: DURATION_MS, accompaniment_mode: production.mode,
        video: { url: sign(`${STORAGE_ORIGIN}/storage/final.mp4`), expires_at: new Date(expires).toISOString() },
        words: { url: sign(`${STORAGE_ORIGIN}/words/${pkg.id}.json`), expires_at: new Date(expires).toISOString() },
      }
      this.playerDescriptors.push({ production_id: production.id, package_id: pkg.id, words_url: descriptor.words.url })
      return json(200, descriptor)
    }

    // ---- internal/library
    const lib = /^\/v1\/(favorites|history)(?:\/([^/]+))?$/.exec(p)
    if (lib) {
      const u = await anyUser()
      if (!u) return
      const [, kind, id] = lib
      const store = kind === 'favorites' ? u.favorites : u.history
      if (!id && method === 'GET') {
        const qs = url.searchParams
        const limit = qs.has('limit') ? Number(qs.get('limit')) : 24
        if (!Number.isInteger(limit) || limit < 1 || limit > 100) return problem(400, 'invalid_limit', 'Invalid limit')
        const ids = this.newestFirst(store).filter((pid) => this.productions.some((x) => x.id === pid))
        let start = 0
        const rawCursor = qs.get('cursor')
        if (rawCursor) {
          const cursor = parseCursor(rawCursor)
          const index = cursor && cursor.f === kind ? ids.indexOf(cursor.after) : -1
          if (index < 0) return problem(400, 'invalid_cursor', 'Invalid cursor')
          start = index + 1
        }
        const pageIds = ids.slice(start, start + limit)
        const items = pageIds.map((pid) => {
          const item = this.item(this.productions.find((x) => x.id === pid)!, u)
          return kind === 'history' ? ({ ...item, last_opened_at: new Date(store.get(pid)!).toISOString() } satisfies HistoryItem) : item
        })
        const more = start + limit < ids.length
        return json(200, { items, next_cursor: more ? cursorOf({ f: kind, after: pageIds[pageIds.length - 1] }) : null })
      }
      if (!id && kind === 'history' && method === 'DELETE') {
        u.history.clear()
        return empty(204)
      }
      if (id) {
        const exists = this.productions.some((x) => x.id === id)
        if (kind === 'favorites' && method === 'PUT') {
          if (!exists) return problem(404, 'not_found', 'Production not found')
          const created = !u.favorites.has(id)
          if (created) u.favorites.set(id, this.now())
          return empty(created ? 201 : 200)
        }
        if (method === 'DELETE') {
          store.delete(id)
          return empty(204)
        }
        if (kind === 'history' && method === 'POST') {
          if (!exists) return problem(404, 'not_found', 'Production not found')
          if (this.failHistory) {
            this.failHistory = false
            return problem(500, 'internal_error', 'Internal error')
          }
          const at = this.now()
          u.history.set(id, at)
          return json(200, { production_id: id, last_opened_at: new Date(at).toISOString() })
        }
      }
    }

    this.unexpected.push(line)
    return problem(404, 'not_found', 'Not found')
  }
}
