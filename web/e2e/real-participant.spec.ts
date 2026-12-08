// Real participant acceptance (playwright.real.config.ts, Chromium, after
// real-chromium): for every v1/v2 package the pipeline published
// (e2e/.output/real/packages.json) a fresh participant registers through the
// real proof-of-work endpoint, finds the production in the real catalog,
// plays its latest package with words, keeps a favorite and history, sees a
// real staff republication as the new latest package on the same stable URL,
// is refused every staff package/download/revision/source route, and goes
// through admin disable/enable and a temporary-password reset without losing
// the library. Staff and participant use separate browser contexts; the
// participant credentials exist only in memory for this run. No assertion
// prints a password or a signed URL: secrets and signed URLs are compared as
// booleans or reduced to origin and path first.
import { randomBytes, randomUUID } from 'node:crypto'
import {
  expect, request as playwrightRequest, test,
  type Browser, type BrowserContext, type BrowserContextOptions, type Page, type Response, type TestInfo,
} from '@playwright/test'
import type { AccompanimentMode } from '../src/accompaniment'
import type { CatalogItem, PlayerDescriptor } from '../src/api/catalog'
import type { HistoryList, FavoriteList } from '../src/api/library'
import type { Production } from '../src/api/productions'
import {
  readResults, real, RENDER_TIMEOUT_MS, republishWithChangedVisualizer, resolvePublishedState, saveResult, staffApi,
  watchErrors, type PublishedResult,
} from './support/realStack'

const MODES: AccompanimentMode[] = ['synth', 'demucs_no_vocals']
// Difficulty 20 by default; the bundled Worker/WASM solves it for real.
const REGISTRATION_TIMEOUT_MS = 180_000
// Registration, one real render (at most RENDER_TIMEOUT_MS), two playbacks and the account flow.
const TEST_TIMEOUT_MS = 25 * 60_000
// Kept free after the render for verification, the second playback and the account flow.
const AFTER_RENDER_RESERVE_MS = 5 * 60_000
const GENERIC_LOGIN_ERROR = 'Неверный адрес электронной почты или пароль.'
// The only console errors allowed: the browser reports the deliberate 401/403
// answers (anonymous session probe, revoked session, refused login) as failed
// resource loads.
const EXPECTED_AUTH_FAILURE = /Failed to load resource: the server responded with a status of 40[13]/
// Participant pages may never request these (staff surface and working objects).
const STAFF_SURFACE = [/\/v1\/packages(\/|$|\?)/, /\/v1\/revisions\//, /\/v1\/productions(\/|$|\?)/, /\/v1\/soundfonts/,
  /\/v1\/jobs/, /\/v1\/admin\//, /\/download(\?|$)/, /manifest\.json/, /\/sources\//, /\/stems\//, /\.sf2(\?|$)/]

const catalogRows = (page: Page) => page.getByRole('region', { name: 'Каталог' }).getByRole('listitem')
const recentSection = (page: Page) => page.locator('section', { has: page.getByRole('heading', { name: 'Недавние' }) })
const favoritesSection = (page: Page) => page.locator('section', { has: page.getByRole('heading', { name: 'Избранное' }) })
/** Origin and path only: never the query string of a signed URL. */
const withoutQuery = (u: string) => {
  const url = new URL(u)
  return url.protocol === 'data:' || url.protocol === 'blob:' ? url.protocol : url.origin + url.pathname
}
/** Console errors with any query string removed. */
const redacted = (errors: string[]) => errors.map((e) => e.replace(/\?\S*/g, '?…'))

/** A context with this project's device options (like the `page` fixture's). */
function newProjectContext(browser: Browser, testInfo: TestInfo) {
  const use = testInfo.project.use
  const options: BrowserContextOptions = {
    baseURL: use.baseURL, viewport: use.viewport, userAgent: use.userAgent, deviceScaleFactor: use.deviceScaleFactor,
    isMobile: use.isMobile, hasTouch: use.hasTouch, locale: use.locale, timezoneId: use.timezoneId,
  }
  return browser.newContext(options)
}

async function login(page: Page, email: string, password: string): Promise<Response> {
  await page.goto('/login')
  await page.getByLabel('Электронная почта').fill(email)
  await page.getByLabel('Пароль').fill(password)
  const answered = page.waitForResponse((r) => r.request().method() === 'POST' && new URL(r.url()).pathname === '/v1/auth/login')
  await page.getByRole('button', { name: 'Войти' }).click()
  return answered
}

/**
 * Opens /catalog/{id} and returns the player descriptor the page itself
 * loaded, after the page's own history write and its words.json download
 * from the storage origin both answered 200.
 */
async function openPlayer(page: Page, productionId: string, via?: () => Promise<void>): Promise<PlayerDescriptor> {
  const path = (r: Response) => new URL(r.url()).pathname
  const descriptor = page.waitForResponse((r) => path(r) === `/v1/catalog/${productionId}/player`)
  const history = page.waitForResponse((r) => r.request().method() === 'POST' && path(r) === `/v1/history/${productionId}`)
  const words = page.waitForResponse((r) => r.request().method() === 'GET'
    && path(r).includes(`/packages/${productionId}/`) && path(r).endsWith('/lyrics/words.json'))
  if (via) await via()
  else await page.goto(`/catalog/${productionId}`)
  await expect(page).toHaveURL(new RegExp(`/catalog/${productionId}$`))
  const res = await descriptor
  expect(res.status()).toBe(200)
  const d = (await res.json()) as PlayerDescriptor
  expect((await history).status(), 'history write of this opening').toBe(200)
  const wordsRes = await words
  expect(wordsRes.status(), 'words.json from the storage origin').toBe(200)
  expect(withoutQuery(wordsRes.url()), 'words.json of the descriptor package').toBe(withoutQuery(d.words.url))
  await expect(page.getByText('историю обновить не удалось')).toHaveCount(0)
  return d
}

/** The descriptor names exactly this package's two files, signed on another origin. */
function expectSignedPair(d: PlayerDescriptor, productionId: string, packageId: string, appOrigin: string) {
  for (const [signed, path] of [[d.video, 'video/final.mp4'], [d.words, 'lyrics/words.json']] as const) {
    const url = new URL(signed.url)
    expect(url.origin).not.toBe(appOrigin)
    expect(url.pathname.endsWith(`/packages/${productionId}/${packageId}/${path}`), url.pathname).toBe(true)
    expect(/^[0-9a-f]{64}$/.test(url.searchParams.get('X-Amz-Signature') ?? ''), `${path} carries a SigV4 signature`).toBe(true)
    expect(Date.parse(signed.expires_at)).toBeGreaterThan(Date.now())
  }
}

/** Real playback of the descriptor's video from the start, with the edited word timing when words exist. */
async function expectPlayback(page: Page, d: PlayerDescriptor, r: PublishedResult) {
  const video = page.locator('video')
  await expect(page.getByRole('heading', { name: d.title, level: 1 })).toBeVisible()
  await expect.poll(async () => (await video.getAttribute('src')) === d.video.url,
    { message: 'the video element plays the descriptor video URL' }).toBe(true)
  await expect.poll(() => video.evaluate((v: HTMLVideoElement) => v.readyState), { timeout: 60_000 }).toBeGreaterThanOrEqual(1)
  expect(await video.evaluate((v: HTMLVideoElement) => v.currentTime)).toBe(0)
  const duration = await video.evaluate((v: HTMLVideoElement) => v.duration)
  expect(Math.abs(duration * 1000 - r.durationMs)).toBeLessThanOrEqual(150)
  await page.getByRole('button', { name: 'Воспроизвести' }).click()
  await expect.poll(() => video.evaluate((v: HTMLVideoElement) => v.currentTime), { timeout: 30_000 }).toBeGreaterThan(0.3)
  // openPlayer saw this package's words.json answer 200; the captions render it.
  await expect(page.getByRole('region', { name: 'Субтитры' })).toHaveCount(1)
  await expect(page.getByText('Не удалось загрузить субтитры.')).toHaveCount(0)
  if (r.word) {
    const w = r.word
    const active = page.locator('[data-word][data-state="active"]')
    const seek = (ms: number) =>
      video.evaluate((v: HTMLVideoElement, t: number) => {
        v.pause()
        v.currentTime = t
      }, ms / 1000)
    await seek((w.startMs + w.endMs) / 2)
    await expect(active).toHaveText(w.text)
    await seek((w.endMs + w.oldEndMs) / 2)
    await expect(active.filter({ hasText: w.text })).toHaveCount(0)
  }
  await video.evaluate((v: HTMLVideoElement) => v.pause())
}

/** The descriptor's safe fields (never its signed URLs). */
function expectDescriptor(d: PlayerDescriptor, expected: { productionId: string; packageId: string; mode: AccompanimentMode; durationMs: number }) {
  expect(Object.keys(d).sort()).toEqual(
    ['accompaniment_mode', 'artist', 'duration_ms', 'language', 'package_id', 'production_id', 'title', 'video', 'words'])
  expect(d.production_id).toBe(expected.productionId)
  expect(d.package_id).toBe(expected.packageId)
  expect(d.accompaniment_mode).toBe(expected.mode)
  expect(d.duration_ms).toBe(expected.durationMs)
}

async function participantGet<T>(page: Page, path: string): Promise<T> {
  const res = await page.request.get(path)
  expect(res.status(), `${path}: ${await res.text()}`).toBe(200)
  return (await res.json()) as T
}

for (const fixture of ['ru-audio.wav', 'en-video.mp4']) {
  for (const mode of MODES) {
    test(`real participant ${fixture} ${mode}: register, play the latest package, keep the library across a republish and an account reset`, async ({ browser }, testInfo) => {
      test.setTimeout(TEST_TIMEOUT_MS)
      const started = Date.now()
      const recorded = readResults().find((x) => x.fixture === fixture && x.mode === mode)
      expect(recorded, `no ${mode} package recorded for ${fixture} (run the real-chromium project first)`).toBeDefined()
      if (!recorded) return
      const appOrigin = new URL(testInfo.project.use.baseURL!).origin

      // Closed in reverse order whatever fails, including the second newContext.
      const contexts: BrowserContext[] = []
      try {
        const staff = await newProjectContext(browser, testInfo)
        contexts.push(staff)
        const participant = await newProjectContext(browser, testInfo)
        contexts.push(participant)

        // Staff signs in once in its own context; its session drives the admin UI and the staff API.
        const admin = await staff.newPage()
        await admin.setViewportSize({ width: 1366, height: 900 })
        expect((await login(admin, real.email, real.password)).status()).toBe(200)
        await expect(admin).toHaveURL(/\/productions$/)
        const adminErrors = watchErrors(admin)
        // packages.json may be stale after an interrupted run: start from the stack's state.
        const r = await resolvePublishedState(staff.request, recorded)
        const { title } = await staffApi<Production>(staff.request, 'GET', `/v1/productions/${r.productionId}`)

        // Unique in-memory participant credentials.
        const email = `participant-${randomUUID()}@acceptance.example.com`
        const password = `Pa-${randomBytes(12).toString('hex')}`
        const temporary = `Tmp-${randomBytes(12).toString('hex')}`
        const finalPassword = `Fin-${randomBytes(12).toString('hex')}`

        const page = await participant.newPage()
        const errors = watchErrors(page)
        await page.setViewportSize({ width: 1280, height: 900 })
        const requested: string[] = []
        page.on('request', (req) => requested.push(req.url()))

        // 1. Registration through the real challenge endpoint and the bundled PoW worker.
        await page.goto('/register')
        await page.getByLabel('Электронная почта').fill(email)
        await page.getByLabel('Пароль').fill(password)
        const challengeRes = page.waitForResponse((res) => new URL(res.url()).pathname === '/v1/auth/register/challenge')
        // The register request leaves only after the browser solved the challenge.
        const registerRes = page.waitForResponse((res) => new URL(res.url()).pathname === '/v1/auth/register',
          { timeout: REGISTRATION_TIMEOUT_MS })
        await page.getByRole('button', { name: 'Зарегистрироваться' }).click()
        const challenge = await challengeRes
        expect(challenge.status()).toBe(200)
        const { difficulty } = (await challenge.json()) as { difficulty: number }
        expect(difficulty).toBeGreaterThanOrEqual(18)
        expect(difficulty).toBeLessThanOrEqual(24)
        const registered = await registerRes
        expect(registered.status()).toBe(201)
        expect(await registered.json()).toEqual({ id: expect.any(String), email, role: 'participant', must_change_password: false })
        await expect(page).toHaveURL(/\/catalog$/, { timeout: REGISTRATION_TIMEOUT_MS })
        await expect(page.getByRole('heading', { name: 'Каталог', level: 1 })).toBeVisible()
        // Before registration only the anonymous session probe may answer 401.
        const anonymous = errors.length
        expect(redacted(errors).filter((e) => !EXPECTED_AUTH_FAILURE.test(e))).toEqual([])

        // 2. The production is in the catalog with its mode; the stable URL plays the latest package.
        await page.getByLabel('Поиск').fill(title)
        await page.getByRole('button', { name: 'Найти' }).click()
        const row = catalogRows(page).filter({ hasText: title })
        await expect(row).toHaveCount(1)
        const items = (await participantGet<{ items: CatalogItem[] }>(page, `/v1/catalog?q=${encodeURIComponent(title)}`)).items
        expect(items).toHaveLength(1)
        expect(Object.keys(items[0]).sort()).toEqual(
          ['accompaniment_mode', 'artist', 'duration_ms', 'is_favorite', 'language', 'production_id', 'published_at', 'title'])
        expect(items[0]).toMatchObject({ production_id: r.productionId, accompaniment_mode: mode, language: r.language, duration_ms: r.durationMs })
        const v1 = await openPlayer(page, r.productionId, () => row.getByRole('link', { name: title }).click())
        expectDescriptor(v1, { productionId: r.productionId, packageId: r.packageId, mode, durationMs: r.durationMs })
        expectSignedPair(v1, r.productionId, r.packageId, appOrigin)
        await expectPlayback(page, v1, r)

        // 3. Favorite and history (both keyed by the production).
        await page.getByRole('link', { name: '← Вернуться в каталог' }).click()
        await expect(recentSection(page).getByRole('link', { name: title })).toHaveAttribute('href', `/catalog/${r.productionId}`)
        await page.getByLabel('Поиск').fill(title)
        await page.getByRole('button', { name: 'Найти' }).click()
        const favorite = catalogRows(page).filter({ hasText: title }).getByRole('button', { name: `Избранное: ${title}` })
        await favorite.click()
        await expect(favorite).toHaveAttribute('aria-pressed', 'true')
        await expect(favoritesSection(page).getByRole('link', { name: title })).toHaveAttribute('href', `/catalog/${r.productionId}`)
        const history1 = await participantGet<HistoryList>(page, '/v1/history')
        expect(history1.items.map((i) => i.production_id)).toEqual([r.productionId])
        expect((await participantGet<FavoriteList>(page, '/v1/favorites')).items.map((i) => i.production_id)).toEqual([r.productionId])

        // 4. Staff republishes a real child revision (changed visualizer) in the same mode,
        //    bounded so the rest of the test keeps its share of the timeout.
        const renderTimeout = Math.max(60_000,
          Math.min(RENDER_TIMEOUT_MS, TEST_TIMEOUT_MS - (Date.now() - started) - AFTER_RENDER_RESERVE_MS))
        const v2result = await republishWithChangedVisualizer(staff.request, r, renderTimeout)
        saveResult(v2result)

        // 5. The same stable URL now opens the new latest package; the library still names the production.
        const v2 = await openPlayer(page, r.productionId)
        expectDescriptor(v2, { productionId: r.productionId, packageId: v2result.packageId, mode, durationMs: r.durationMs })
        expect(v2.package_id).not.toBe(v1.package_id)
        expectSignedPair(v2, r.productionId, v2result.packageId, appOrigin)
        await expectPlayback(page, v2, v2result)
        const history2 = await participantGet<HistoryList>(page, '/v1/history')
        expect(history2.items.map((i) => i.production_id)).toEqual([r.productionId])
        expect(Date.parse(history2.items[0].last_opened_at)).toBeGreaterThan(Date.parse(history1.items[0].last_opened_at))
        expect((await participantGet<FavoriteList>(page, '/v1/favorites')).items.map((i) => i.production_id)).toEqual([r.productionId])
        await page.goto('/catalog')
        await expect(favoritesSection(page).getByRole('link', { name: title })).toHaveAttribute('href', `/catalog/${r.productionId}`)
        await expect(recentSection(page).getByRole('link', { name: title })).toHaveAttribute('href', `/catalog/${r.productionId}`)

        // The participant UI requested only the participant surface, the app and the signed storage origin.
        const storageOrigin = new URL(v1.video.url).origin
        const seen = requested.map(withoutQuery)
        expect(seen.filter((u) => STAFF_SURFACE.some((re) => re.test(u)))).toEqual([])
        expect(seen.filter((u) => u !== 'data:' && u !== 'blob:' && !u.startsWith(appOrigin + '/') && !u.startsWith(storageOrigin + '/')),
          'no third-party request').toEqual([])
        expect(seen.filter((u) => u.startsWith(storageOrigin + '/')).map((u) => u.split('/').slice(-2).join('/')).sort())
          .toEqual(expect.arrayContaining(['video/final.mp4', 'lyrics/words.json']))
        expect(redacted(errors.slice(anonymous))).toEqual([])

        // 6. A participant session opens no staff package, download, revision or source route.
        const csrf = (await participant.cookies()).find((c) => c.name === 'karaoke_csrf')?.value ?? ''
        for (const [method, path] of [
          ['GET', `/v1/packages/${v2result.packageId}`],
          ['GET', `/v1/packages/${r.packageId}`],
          ['GET', `/v1/packages/${v2result.packageId}/download`],
          ['GET', `/v1/packages/${v2result.packageId}/files/video/final.mp4`],
          ['GET', `/v1/packages/${v2result.packageId}/file-url/video/final.mp4`],
          ['GET', `/v1/packages/${v2result.packageId}/files/manifest.json`],
          ['GET', `/v1/productions/${r.productionId}/packages`],
          ['GET', `/v1/productions/${r.productionId}`],
          ['GET', `/v1/productions/${r.productionId}/revisions`],
          ['GET', `/v1/revisions/${v2result.revisionId}`],
          ['GET', `/v1/productions/${r.productionId}/source-url`],
          ['GET', '/v1/soundfonts'],
          ['GET', '/v1/admin/participants'],
          ['POST', `/v1/revisions/${v2result.revisionId}/render`],
        ] as const) {
          const res = method === 'GET'
            ? await page.request.get(path, { maxRedirects: 0 })
            : await page.request.post(path, { maxRedirects: 0, headers: { 'X-CSRF-Token': csrf }, data: { reviewed: true, accompaniment_mode: 'demucs_no_vocals' } })
          expect(res.status(), `${method} ${path}`).toBe(403)
          expect(res.headers()['location'] === undefined, `${method} ${path} redirects nowhere`).toBe(true)
        }

        // 7. Disable: the open session is revoked and login fails generically.
        await admin.goto('/admin/participants')
        const account = admin.locator('tbody tr').filter({ hasText: email })
        await expect(account).toContainText('Активен')
        await account.getByRole('button', { name: 'Отключить' }).click()
        await expect(account).toContainText('Отключён')
        expect((await page.request.get('/v1/auth/me')).status()).toBe(401)
        await page.reload()
        await expect(page).toHaveURL(/\/login$/)
        const refused = await login(page, email, password)
        expect(refused.status()).toBe(401)
        expect(await refused.json()).toMatchObject({ code: 'invalid_credentials' })
        await expect(page.getByRole('alert')).toHaveText(GENERIC_LOGIN_ERROR)

        // Enable: the same password works again and the library is intact.
        await account.getByRole('button', { name: 'Включить' }).click()
        await expect(account).toContainText('Активен')
        expect((await login(page, email, password)).status()).toBe(200)
        await expect(page).toHaveURL(/\/catalog$/)
        await expect(favoritesSection(page).getByRole('link', { name: title })).toBeVisible()

        // Reset to a temporary password: shown once to the admin, the session ends, a change is forced.
        await account.getByRole('button', { name: 'Сбросить пароль' }).click()
        const dialog = admin.getByRole('dialog', { name: 'Сброс пароля участника' })
        await dialog.getByLabel('Временный пароль').fill(temporary)
        await dialog.getByRole('button', { name: 'Сбросить пароль' }).click()
        await expect.poll(async () => (await dialog.locator('code').textContent())?.trim() === temporary,
          { message: 'the dialog shows the temporary password once' }).toBe(true)
        await expect(account).toContainText('Требуется')
        await dialog.getByRole('button', { name: 'Закрыть' }).click()
        await expect(dialog).toHaveCount(0)
        expect((await admin.content()).includes(temporary), 'the temporary password left the admin page').toBe(false)
        expect((await page.request.get('/v1/auth/me')).status()).toBe(401)
        await page.reload()
        await expect(page).toHaveURL(/\/login$/)
        expect((await login(page, email, temporary)).status()).toBe(200)
        await expect(page).toHaveURL(/\/account\/password$/)
        for (const path of ['/catalog', `/catalog/${r.productionId}`]) {
          await page.goto(path)
          await expect(page).toHaveURL(/\/account\/password$/)
        }
        const gated = await page.request.get('/v1/catalog')
        expect(gated.status()).toBe(403)
        expect(await gated.json()).toMatchObject({ code: 'password_change_required' })
        await page.getByLabel('Текущий пароль').fill(temporary)
        await page.getByLabel('Новый пароль').fill(finalPassword)
        await page.getByRole('button', { name: 'Сменить пароль' }).click()
        // The change returns to the page the participant last tried to open.
        await expect(page).toHaveURL(new RegExp(`/catalog/${r.productionId}$`))
        await page.goto('/catalog')
        await expect(favoritesSection(page).getByRole('link', { name: title })).toHaveAttribute('href', `/catalog/${r.productionId}`)
        await expect(recentSection(page).getByRole('link', { name: title })).toHaveAttribute('href', `/catalog/${r.productionId}`)
        expect((await participantGet<FavoriteList>(page, '/v1/favorites')).items.map((i) => i.production_id)).toEqual([r.productionId])
        expect((await participantGet<HistoryList>(page, '/v1/history')).items.map((i) => i.production_id)).toEqual([r.productionId])
        expect(await participantGet<{ must_change_password: boolean }>(page, '/v1/auth/me')).toMatchObject({ must_change_password: false })

        // The final password signs in from a fresh client; the temporary one no longer does.
        const fresh = await playwrightRequest.newContext({ baseURL: appOrigin })
        try {
          expect((await fresh.post('/v1/auth/login', { data: { email, password: temporary } })).status()).toBe(401)
          expect((await fresh.post('/v1/auth/login', { data: { email, password: finalPassword } })).status()).toBe(200)
        } finally {
          await fresh.dispose()
        }

        expect(redacted(errors).filter((e) => !EXPECTED_AUTH_FAILURE.test(e))).toEqual([])
        expect(redacted(adminErrors)).toEqual([])
      } finally {
        for (const context of contexts.reverse()) await context.close()
      }
    })
  }
}
