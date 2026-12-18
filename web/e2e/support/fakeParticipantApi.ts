import { createHash, randomBytes, randomUUID } from 'node:crypto'
import type { BrowserContext, Page, Route } from '@playwright/test'
import type { AccompanimentMode } from '../../src/accompaniment'
import type { CatalogItem, PlayerDescriptor } from '../../src/api/catalog'
import type { RegistrationChallenge, User } from '../../src/api/identity'
import type { HistoryItem } from '../../src/api/library'
import type { ParticipantAccount } from '../../src/api/participants'

// A stateful stand-in for the participant side of the Go API: identity
// (internal/identity, internal/auth), the latest-package catalog
// (internal/catalog) and the private library (internal/library). It is
// separate from the editor-specific fakeApi.ts. Response shapes, status codes,
// problem codes and the order of validation mirror the handlers and services.
// Sessions are held per browser context, because Playwright request
// interception does not reliably expose the Cookie header on every engine;
// the session and CSRF cookies are still written into the context, so the app
// reads the real karaoke_csrf cookie and the fake checks X-CSRF-Token.
//
// Media: both signed URLs of the player descriptor point at STORAGE_ORIGIN,
// which is cross-origin to the app. The video goes to the range-serving
// storage stand-in (storage-server.mjs) and is never intercepted; the
// words.json request is answered here with test CORS headers (JSON is
// accepted from interception by every engine, media is not).

export const STORAGE_ORIGIN = `http://127.0.0.1:${Number(process.env.E2E_STORAGE_PORT ?? 4180)}`
export const DIFFICULTY = 18
export const ADMIN_EMAIL = 'admin@example.test'
export const ADMIN_PASSWORD = 'Admin-Password-01'
export const EDITOR_EMAIL = 'editor@example.test'
export const EDITOR_PASSWORD = 'Editor-Password-01'
export const PARTICIPANT_PASSWORD = 'Participant-Pass-01'
export const STAR = '5b7d0a52-0c2e-4c8f-9d3a-1f2e3d4c5b6a'
export const NIGHT_CITY = '6c8e1b63-1d3f-4d9a-8e4b-2a3f4e5d6c7b'
/** Header that marks a deliberate direct API probe made by a test (not by the UI). */
export const PROBE_HEADER = 'X-E2E-Probe'
const SIGNED_TTL_MS = 10 * 60_000
const DURATION_MS = 5000
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

/** A handled "METHOD /path" line that belongs to the staff API (spec 15.1: never used by participants). */
export const STAFF_API_LINE = /^(GET|POST|PATCH|PUT|DELETE) \/v1\/(productions|admin|packages|revisions|jobs|previews)(\/|$)/
/** Staff routes the participant UI must never request. */
const STAFF_ROUTE = /^\/v1\/(packages|productions|revisions|soundfonts|jobs|previews|admin)(\/|$)/
/** Package internals participants never fetch: sources, manifests, stems, SoundFonts and ZIP downloads. */
const PACKAGE_FILE = /source|manifest|stems?\b|soundfont|\.sf2\b|\.zip\b|download/i

/**
 * Browser request URLs that a participant must not make: staff routes on the
 * app origin, and package internals on the API (/v1) or the storage origin.
 * Bundled assets (/assets/*) are not API requests and are not inspected.
 */
export function forbiddenParticipantRequests(urls: string[], appOrigin: string): string[] {
  return urls.filter((raw) => {
    const url = new URL(raw)
    const api = url.origin === appOrigin && url.pathname.startsWith('/v1/')
    if (api && STAFF_ROUTE.test(url.pathname)) return true
    return (api || url.origin === STORAGE_ORIGIN) && PACKAGE_FILE.test(url.pathname)
  })
}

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
  /** Storage object of the original track the latest package publishes (storage-server.mjs). */
  original?: 'original.wav' | 'broken.wav'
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

export interface HandledRequest {
  /** The label the browser context was installed with. */
  context: string
  /** "METHOD /path". */
  line: string
  /** Sent by a test's deliberate probe (PROBE_HEADER), not by the UI. */
  probe: boolean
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

const cmp = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0)
const runeLength = (value: string) => [...value].length

export interface CatalogFilter {
  q?: string
  language?: '' | Language
  accompaniment_mode?: '' | AccompanimentMode
  sort?: 'newest' | 'title' | 'artist'
}

/** One intercepted /v1 request with its response helpers. */
class Call {
  readonly url: URL
  readonly method: string
  readonly path: string
  readonly raw: string

  constructor(readonly context: BrowserContext, readonly route: Route) {
    const req = route.request()
    this.url = new URL(req.url())
    this.method = req.method()
    this.path = this.url.pathname
    this.raw = req.postData() ?? ''
  }

  get line() {
    return `${this.method} ${this.path}`
  }

  header(name: string) {
    return this.route.request().headerValue(name)
  }

  json(status: number, body: unknown, headers: Record<string, string> = {}) {
    return this.route.fulfill({ status, contentType: 'application/json', headers: { 'Cache-Control': 'no-store', ...headers }, body: JSON.stringify(body) })
  }

  empty(status: number) {
    return this.route.fulfill({ status, headers: { 'Cache-Control': 'no-store' }, body: '' })
  }

  problem(status: number, code: string, message: string, headers: Record<string, string> = {}) {
    return this.json(status, { code, message }, headers)
  }

  body(): Record<string, unknown> | null {
    try {
      const parsed = JSON.parse(this.raw) as unknown
      return parsed && typeof parsed === 'object' && !Array.isArray(parsed) ? (parsed as Record<string, unknown>) : null
    } catch {
      return null
    }
  }

  /** Like decodeIdentityJSON: an object with only the known fields. */
  strict(fields: string[]): Record<string, unknown> | null {
    const b = this.body()
    return b && Object.keys(b).every((k) => fields.includes(k)) ? b : null
  }
}

export class FakeParticipantApi {
  /** Every request the browser made (all origins), in order. */
  readonly browserRequests: string[] = []
  /** Every /v1 request the fake answered, by context. */
  readonly handled: HandledRequest[] = []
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

  /** The production's packages publish the original track; `broken.wav` is not playable media. */
  publishOriginal(productionId: string, file: 'original.wav' | 'broken.wav' = 'original.wav') {
    this.productions.find((p) => p.id === productionId)!.original = file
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

  /** Handled lines of a context that match `pattern` and were not deliberate test probes. */
  nonProbeCalls(context: string, pattern: RegExp = STAFF_API_LINE): string[] {
    return this.handled.filter((h) => h.context === context && !h.probe && pattern.test(h.line)).map((h) => h.line)
  }

  // ---- installation -------------------------------------------------------------

  /** Routes /v1 and the signed words URLs of a context; `label` names the context in `handled`. */
  async install(context: BrowserContext, label = 'participant') {
    context.on('request', (req) => this.browserRequests.push(req.url()))
    await context.route((url) => url.pathname.startsWith('/v1/') && url.origin !== STORAGE_ORIGIN, (route) => this.handle(context, label, route))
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

  private async startSession(context: BrowserContext, user: FakeUser, origin: string) {
    const session: Session = { token: randomBytes(16).toString('hex'), csrf: randomBytes(16).toString('hex'), userId: user.id }
    this.sessions.set(session.token, session)
    this.contextSessions.set(context, session.token)
    await context.addCookies([
      { name: 'karaoke_session', value: session.token, url: origin, httpOnly: true, sameSite: 'Lax' },
      { name: 'karaoke_csrf', value: session.csrf, url: origin, httpOnly: false, sameSite: 'Lax' },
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

  private async handle(context: BrowserContext, label: string, route: Route) {
    const call = new Call(context, route)
    this.handled.push({ context: label, line: call.line, probe: (await call.header(PROBE_HEADER)) !== null })
    if (call.raw) this.bodies.push({ line: call.line, body: call.raw })

    // Middleware (internal/auth): session from the context, the password gate, CSRF.
    // A disabled account has no session here: disabling revokes every session
    // (SetParticipantActiveAndRevoke), so the middleware's account_disabled
    // answer cannot be reached through this fake.
    const token = this.contextSessions.get(context)
    const session = token ? this.sessions.get(token) : undefined
    const user = session ? this.users.find((u) => u.id === session.userId) : undefined
    if (user && session) {
      const gateAllowed = (call.method === 'GET' && call.path === '/v1/auth/me') ||
        (call.method === 'POST' && (call.path === '/v1/auth/logout' || call.path === '/v1/auth/password/change'))
      if (user.must_change_password && !gateAllowed) return call.problem(403, 'password_change_required', 'Password change required')
      if (!['GET', 'HEAD', 'OPTIONS'].includes(call.method) && call.path !== '/v1/auth/login' &&
        (await call.header('x-csrf-token')) !== session.csrf) {
        return call.problem(403, 'csrf_failed', 'CSRF validation failed')
      }
    }

    for (const routes of [this.authRoutes, this.identityRoutes, this.adminRoutes, this.staffRoutes, this.catalogRoutes, this.libraryRoutes]) {
      if (await routes.call(this, call, user)) return
    }
    this.unexpected.push(call.line)
    return call.problem(404, 'not_found', 'Not found')
  }

  /** RequireRole: 401 without a user, 403 for other roles; null when the call was answered. */
  private async requireRole(call: Call, user: FakeUser | undefined, ...roles: Role[]): Promise<FakeUser | null> {
    if (!user) {
      await call.problem(401, 'unauthenticated', 'Authentication required')
      return null
    }
    if (!roles.includes(user.role)) {
      await call.problem(403, 'forbidden', 'Insufficient permissions')
      return null
    }
    return user
  }

  private anyUser(call: Call, user: FakeUser | undefined) {
    return this.requireRole(call, user, 'admin', 'editor', 'participant')
  }

  // internal/auth
  private async authRoutes(call: Call, user: FakeUser | undefined): Promise<boolean> {
    if (call.method === 'POST' && call.path === '/v1/auth/login') {
      const b = call.body()
      const email = typeof b?.email === 'string' ? b.email : ''
      const found = this.users.find((u) => u.email.toLowerCase() === email.toLowerCase())
      if (!found || found.password !== b?.password || !found.active) {
        this.loginStatuses.push({ email, status: 401, code: 'invalid_credentials' })
        await call.problem(401, 'invalid_credentials', 'Invalid email or password')
        return true
      }
      this.loginStatuses.push({ email, status: 200 })
      await this.startSession(call.context, found, call.url.origin)
      await call.json(200, this.publicUser(found))
      return true
    }
    if (call.method === 'GET' && call.path === '/v1/auth/me') {
      const u = await this.anyUser(call, user)
      if (u) await call.json(200, this.publicUser(u))
      return true
    }
    if (call.method === 'POST' && call.path === '/v1/auth/logout') {
      if (await this.anyUser(call, user)) {
        await this.endSession(call.context)
        await call.empty(204)
      }
      return true
    }
    return false
  }

  // internal/identity: registration and password change
  private async identityRoutes(call: Call, user: FakeUser | undefined): Promise<boolean> {
    if (call.method === 'POST' && call.path === '/v1/auth/register/challenge') {
      if (call.raw.trim() !== '') {
        await call.problem(400, 'invalid_request', 'Invalid request body')
        return true
      }
      if (this.challengeRateLimit !== null) {
        const retry = this.challengeRateLimit
        this.challengeRateLimit = null
        await call.problem(429, 'rate_limited', 'Too many challenge requests; try again later', { 'Retry-After': String(retry) })
        return true
      }
      const expired = this.expireChallenge
      this.expireChallenge = false
      const issued: IssuedChallenge = {
        challenge_id: randomUUID(), challenge: randomBytes(16).toString('hex'), difficulty: DIFFICULTY,
        expires_at: new Date(Date.now() + (expired ? -1000 : 5 * 60_000)).toISOString(), consumed: false,
      }
      this.challenges.push(issued)
      const { consumed: _consumed, ...wire } = issued
      await call.json(200, wire)
      return true
    }
    if (call.method === 'POST' && call.path === '/v1/auth/register') {
      const b = call.strict(['email', 'password', 'challenge_id', 'challenge', 'nonce'])
      if (!b) {
        await call.problem(400, 'invalid_request', 'Invalid request body')
        return true
      }
      const attempt: RegistrationAttempt = {
        challenge_id: String(b.challenge_id ?? ''), challenge: String(b.challenge ?? ''), nonce: String(b.nonce ?? ''), status: 0,
      }
      this.registrations.push(attempt)
      const reply = async (status: number, code: string, message: string) => {
        attempt.status = status
        await call.problem(status, code, message)
        return true
      }
      // identity.Service.Register: email, password, then the challenge.
      const email = typeof b.email === 'string' ? b.email.trim() : ''
      if (!email.includes('@')) return reply(422, 'invalid_email', 'Invalid email address')
      const password = typeof b.password === 'string' ? b.password : ''
      if (runeLength(password) < 12 || runeLength(password) > 128) return reply(422, 'invalid_password', 'Password must contain 12-128 characters')
      const stored = this.challenges.find((c) => c.challenge_id === attempt.challenge_id)
      // An expired or consumed challenge is refused without consuming it (service.go).
      if (!stored || stored.challenge !== attempt.challenge || stored.consumed || Date.parse(stored.expires_at) <= Date.now() ||
        !isCanonicalNonce(attempt.challenge, attempt.nonce, stored.difficulty)) {
        return reply(400, 'invalid_challenge', 'Invalid or expired registration challenge')
      }
      stored.consumed = true
      if (this.users.some((u) => u.email.toLowerCase() === email.toLowerCase())) return reply(409, 'registration_unavailable', 'Registration is unavailable')
      const created = this.addUser(email, password, 'participant', new Date(this.now()).toISOString())
      await this.startSession(call.context, created, call.url.origin)
      attempt.status = 201
      await call.json(201, this.publicUser(created))
      return true
    }
    if (call.method === 'POST' && call.path === '/v1/auth/password/change') {
      const u = await this.anyUser(call, user)
      if (!u) return true
      const b = call.strict(['current_password', 'new_password'])
      if (!b) {
        await call.problem(400, 'invalid_request', 'Invalid request body')
        return true
      }
      if (b.current_password !== u.password) {
        await call.problem(401, 'invalid_credentials', 'Invalid current password')
        return true
      }
      const next = typeof b.new_password === 'string' ? b.new_password : ''
      if (runeLength(next) < 12 || runeLength(next) > 128) {
        await call.problem(422, 'invalid_password', 'Password must contain 12-128 characters')
        return true
      }
      u.password = next
      u.must_change_password = false
      this.revokeSessions(u.id)
      await this.startSession(call.context, u, call.url.origin)
      await call.json(200, this.publicUser(u))
      return true
    }
    return false
  }

  // internal/identity: participant administration
  private async adminRoutes(call: Call, user: FakeUser | undefined): Promise<boolean> {
    if (call.path !== '/v1/admin/participants' && !call.path.startsWith('/v1/admin/participants/')) return false
    const admin = await this.requireRole(call, user, 'admin')
    if (!admin) return true
    if (call.method === 'GET' && call.path === '/v1/admin/participants') {
      // repository.ListParticipants: ORDER BY created_at DESC, id
      const items: ParticipantAccount[] = this.users
        .filter((u) => u.role === 'participant')
        .sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at) || cmp(a.id, b.id))
        .map((u) => ({ id: u.id, email: u.email, active: u.active, must_change_password: u.must_change_password, created_at: u.created_at }))
      this.participantLists.push(items)
      await call.json(200, { items })
      return true
    }
    const m = /^\/v1\/admin\/participants\/([^/]+)(\/password-reset)?$/.exec(call.path)
    if (!m) return false
    const id = m[1]
    const target = this.users.find((u) => u.id === id && u.role === 'participant')
    if (call.method === 'PATCH' && !m[2]) {
      const b = call.strict(['active'])
      if (!b) {
        await call.problem(400, 'invalid_request', 'Invalid request body')
      } else if (typeof b.active !== 'boolean') {
        await call.problem(422, 'invalid_active', 'Active must be a boolean')
      } else if (!b.active && id === admin.id) {
        await call.problem(403, 'forbidden', 'Insufficient permissions')
      } else if (!UUID.test(id) || !target) {
        await call.problem(404, 'not_found', 'Not found')
      } else {
        target.active = b.active
        this.revokeSessions(target.id)
        await call.empty(204)
      }
      return true
    }
    if (call.method === 'POST' && m[2]) {
      const b = call.strict(['new_temporary_password'])
      if (!b) {
        await call.problem(400, 'invalid_request', 'Invalid request body')
        return true
      }
      // service.ResetParticipantPassword: malformed id, then length, then an unknown participant.
      const temporary = typeof b.new_temporary_password === 'string' ? b.new_temporary_password : ''
      if (!UUID.test(id)) {
        await call.problem(404, 'not_found', 'Not found')
      } else if (runeLength(temporary) < 12 || runeLength(temporary) > 128) {
        this.resets.push({ id, status: 422 })
        await call.problem(422, 'invalid_password', 'Password must contain 12-128 characters')
      } else if (!target) {
        await call.problem(404, 'not_found', 'Not found')
      } else {
        target.password = temporary
        target.must_change_password = true
        this.revokeSessions(target.id)
        this.resets.push({ id, status: 200 })
        await call.json(200, { temporary_password: temporary })
      }
      return true
    }
    return false
  }

  // The staff landing page reached by editors and admins in these tests.
  private async staffRoutes(call: Call, user: FakeUser | undefined): Promise<boolean> {
    if (call.method !== 'GET' || call.path !== '/v1/productions') return false
    if (await this.requireRole(call, user, 'admin', 'editor')) await call.json(200, { items: [] })
    return true
  }

  // internal/catalog
  private async catalogRoutes(call: Call, user: FakeUser | undefined): Promise<boolean> {
    if (call.method === 'GET' && call.path === '/v1/catalog') {
      const u = await this.anyUser(call, user)
      if (!u) return true
      this.catalogUrls.push(call.url)
      const qs = call.url.searchParams
      // catalog.normalizeListFilter: trimmed and lowercased before validation.
      const norm = (name: string) => (qs.get(name) ?? '').trim().toLowerCase()
      const language = norm('language')
      const mode = norm('accompaniment_mode')
      const sort = norm('sort') || 'newest'
      const limit = qs.has('limit') ? Number(qs.get('limit')) : 24
      if (!['', 'ru', 'en'].includes(language) || !['', 'synth', 'demucs_no_vocals'].includes(mode) ||
        !['newest', 'title', 'artist'].includes(sort) || !Number.isInteger(limit) || limit < 0 || limit > 100) {
        await call.problem(400, 'invalid_filter', 'Invalid catalog filters')
        return true
      }
      const filter: CatalogFilter = {
        q: (qs.get('q') ?? '').trim().toLowerCase(), language: language as CatalogFilter['language'],
        accompaniment_mode: mode as CatalogFilter['accompaniment_mode'], sort: sort as CatalogFilter['sort'],
      }
      const signature = JSON.stringify([filter.q, language, mode, sort])
      const rows = this.filtered(filter)
      let start = 0
      const rawCursor = qs.get('cursor')
      if (rawCursor) {
        const cursor = parseCursor(rawCursor)
        const index = cursor ? rows.findIndex((r) => r.id === cursor.after) : -1
        if (!cursor || cursor.f !== signature || index < 0) {
          await call.problem(400, 'invalid_cursor', 'Invalid cursor')
          return true
        }
        start = index + 1
      }
      const pageSize = limit || 24
      const pageRows = rows.slice(start, start + pageSize)
      const more = start + pageSize < rows.length
      await call.json(200, {
        items: pageRows.map((r) => this.item(r, u)),
        next_cursor: more ? cursorOf({ f: signature, after: pageRows[pageRows.length - 1].id }) : null,
      })
      return true
    }
    const player = /^\/v1\/catalog\/([^/]+)\/player$/.exec(call.path)
    if (call.method === 'GET' && player) {
      const u = await this.anyUser(call, user)
      if (!u) return true
      if (call.url.search !== '') {
        await call.problem(400, 'invalid_request', 'Invalid player request')
        return true
      }
      const production = this.productions.find((x) => x.id === player[1])
      if (!production) {
        await call.problem(404, 'not_found', 'Production not found')
        return true
      }
      const pkg = this.latest(production)
      const expires = Date.now() + SIGNED_TTL_MS
      const sign = (base: string) => `${base}?X-Amz-Signature=e2e&pkg=${pkg.id}&exp=${expires}&t=${u.id}`
      const descriptor: PlayerDescriptor = {
        production_id: production.id, package_id: pkg.id, title: production.title, artist: production.artist,
        language: production.language, duration_ms: DURATION_MS, accompaniment_mode: production.mode,
        video: { url: sign(`${STORAGE_ORIGIN}/storage/final.mp4`), expires_at: new Date(expires).toISOString() },
        words: { url: sign(`${STORAGE_ORIGIN}/words/${pkg.id}.json`), expires_at: new Date(expires).toISOString() },
        ...(production.original
          ? { original: { url: sign(`${STORAGE_ORIGIN}/storage/${production.original}`), expires_at: new Date(expires).toISOString() } }
          : {}),
      }
      this.playerDescriptors.push({ production_id: production.id, package_id: pkg.id, words_url: descriptor.words.url })
      await call.json(200, descriptor)
      return true
    }
    return false
  }

  // internal/library
  private async libraryRoutes(call: Call, user: FakeUser | undefined): Promise<boolean> {
    const lib = /^\/v1\/(favorites|history)(?:\/([^/]+))?$/.exec(call.path)
    if (!lib) return false
    const u = await this.anyUser(call, user)
    if (!u) return true
    const [, kind, id] = lib
    const store = kind === 'favorites' ? u.favorites : u.history
    if (!id && call.method === 'GET') {
      const qs = call.url.searchParams
      const limit = qs.has('limit') ? Number(qs.get('limit')) : 24
      if (!Number.isInteger(limit) || limit < 1 || limit > 100) {
        await call.problem(400, 'invalid_limit', 'Invalid limit')
        return true
      }
      const ids = this.newestFirst(store).filter((pid) => this.productions.some((x) => x.id === pid))
      let start = 0
      const rawCursor = qs.get('cursor')
      if (rawCursor) {
        const cursor = parseCursor(rawCursor)
        const index = cursor && cursor.f === kind ? ids.indexOf(cursor.after) : -1
        if (index < 0) {
          await call.problem(400, 'invalid_cursor', 'Invalid cursor')
          return true
        }
        start = index + 1
      }
      const pageIds = ids.slice(start, start + limit)
      const items = pageIds.map((pid) => {
        const item = this.item(this.productions.find((x) => x.id === pid)!, u)
        return kind === 'history' ? ({ ...item, last_opened_at: new Date(store.get(pid)!).toISOString() } satisfies HistoryItem) : item
      })
      const more = start + limit < ids.length
      await call.json(200, { items, next_cursor: more ? cursorOf({ f: kind, after: pageIds[pageIds.length - 1] }) : null })
      return true
    }
    if (!id && kind === 'history' && call.method === 'DELETE') {
      u.history.clear()
      await call.empty(204)
      return true
    }
    if (!id) return false
    const exists = this.productions.some((x) => x.id === id)
    if (kind === 'favorites' && call.method === 'PUT') {
      if (!exists) {
        await call.problem(404, 'not_found', 'Production not found')
        return true
      }
      const created = !u.favorites.has(id)
      if (created) u.favorites.set(id, this.now())
      await call.empty(created ? 201 : 200)
      return true
    }
    if (call.method === 'DELETE') {
      store.delete(id)
      await call.empty(204)
      return true
    }
    if (kind === 'history' && call.method === 'POST') {
      if (!exists) {
        await call.problem(404, 'not_found', 'Production not found')
      } else if (this.failHistory) {
        this.failHistory = false
        await call.problem(500, 'internal_error', 'Internal error')
      } else {
        const at = this.now()
        u.history.set(id, at)
        await call.json(200, { production_id: id, last_opened_at: new Date(at).toISOString() })
      }
      return true
    }
    return false
  }
}

// ---- browser helpers shared by the participant and admin specs ----------------------

/** A request that is expected to fail in a test (its console error is then not a test failure). */
export interface ExpectedFailure {
  method: string
  path: string | RegExp
  status: number
}

/** The session probe: GET /v1/auth/me answers 401 on the login/register pages and after a revoked session. */
export const ANONYMOUS_PROBE: ExpectedFailure = { method: 'GET', path: '/v1/auth/me', status: 401 }

export interface ObservedFailure {
  method: string
  path: string
  status: number
}

/**
 * Collects page errors (never filtered), console errors and every failed
 * response. A console error is excused only when it is a resource error of a
 * request this test expects to fail: same path, the status in the message,
 * and a failed response with that method, path and status really observed.
 */
export function watchErrors(page: Page, expected: ExpectedFailure[] = []) {
  const pageErrors: string[] = []
  const consoleErrors: Array<{ text: string; url: string }> = []
  const failures: ObservedFailure[] = []
  page.on('pageerror', (err) => pageErrors.push(err.message))
  page.on('response', (response) => {
    if (response.status() >= 400) {
      failures.push({ method: response.request().method(), path: new URL(response.url()).pathname, status: response.status() })
    }
  })
  page.on('console', (msg) => {
    if (msg.type() === 'error') consoleErrors.push({ text: msg.text(), url: msg.location().url })
  })
  const allowed = [ANONYMOUS_PROBE, ...expected]
  const pathMatches = (pattern: string | RegExp, path: string) => (typeof pattern === 'string' ? pattern === path : pattern.test(path))
  return {
    /** Every failed response (status >= 400) the page received. */
    failures,
    /** Page errors and the console errors no expected failed request explains. */
    unexpected(): string[] {
      const out = pageErrors.map((m) => `pageerror: ${m}`)
      for (const c of consoleErrors) {
        let path = ''
        try {
          path = new URL(c.url).pathname
        } catch {
          // No location: never excused.
        }
        const excused = path !== '' && allowed.some((a) =>
          pathMatches(a.path, path) && new RegExp(`\\b${a.status}\\b`).test(c.text) &&
          failures.some((f) => f.path === path && f.method === a.method && f.status === a.status))
        if (!excused) out.push(`console: ${c.text} (${c.url})`)
      }
      return out
    },
  }
}

export async function login(page: Page, email: string, password: string) {
  await page.goto('/login')
  await page.getByLabel('Электронная почта').fill(email)
  await page.getByLabel('Пароль').fill(password)
  await page.getByRole('button', { name: 'Войти' }).click()
}
