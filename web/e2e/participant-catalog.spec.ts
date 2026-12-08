import { expect, test, type Locator, type Page } from '@playwright/test'
import {
  FakeParticipantApi,
  NIGHT_CITY,
  PARTICIPANT_PASSWORD,
  STAR,
  STORAGE_ORIGIN,
  forbiddenParticipantRequests,
  isCanonicalNonce,
  login,
  watchErrors,
} from './support/fakeParticipantApi'

// Participant acceptance against the production build: the real registration
// Web Worker (hash-wasm) solves difficulty-18 challenges, the catalog, library
// and player talk to a stateful fake of the Go API (fakeParticipantApi.ts),
// and the video takes the real network path to the range-serving storage
// stand-in (storage-server.mjs) on another origin. Only the words.json on
// that same storage origin is answered by the fake, with test CORS headers.

// Difficulty 18 is solved for real in the browser; one solve can take seconds.
const REGISTRATION_TIMEOUT_MS = 150_000

const videoTime = (page: Page) => page.locator('video').evaluate((v: HTMLVideoElement) => v.currentTime)
const catalogRows = (page: Page) => page.getByRole('region', { name: 'Каталог' }).getByRole('listitem')
const recentSection = (page: Page) => page.locator('section', { has: page.getByRole('heading', { name: 'Недавние' }) })
const favoritesSection = (page: Page) => page.locator('section', { has: page.getByRole('heading', { name: 'Избранное' }) })

/**
 * Titles of the catalog result rows, in order. Read with a DOM query: in the
 * Playwright Firefox build, allTextContents() on a locator chained from the
 * region/listitem role locators crashes the content process (SIGSEGV) on
 * this page, while plain evaluation is stable on every engine.
 */
async function rowTitles(page: Page): Promise<string[]> {
  return page.evaluate(() =>
    [...document.querySelectorAll('section[aria-label="Каталог"] [role="listitem"] h3')].map((h) => h.textContent ?? ''))
}

async function expectPlays(page: Page) {
  const video = page.locator('video')
  await expect(video).toHaveCount(1)
  await expect.poll(() => video.evaluate((v: HTMLVideoElement) => v.readyState), { timeout: 15_000 }).toBeGreaterThanOrEqual(1)
  await page.getByRole('button', { name: 'Воспроизвести' }).click()
  await expect.poll(() => videoTime(page), { timeout: 15_000, message: 'video.currentTime advances' }).toBeGreaterThan(0.3)
}

async function register(page: Page, email: string) {
  await page.goto('/register')
  await page.getByLabel('Электронная почта').fill(email)
  await page.getByLabel('Пароль').fill(PARTICIPANT_PASSWORD)
  await page.getByRole('button', { name: 'Зарегистрироваться' }).click()
}

/** Presses Tab (or Shift+Tab) until the target holds focus; fails if it is not reachable by keyboard. */
async function tabTo(page: Page, target: Locator, key: 'Tab' | 'Shift+Tab' = 'Tab', max = 40) {
  for (let i = 0; i < max; i++) {
    if (await target.evaluate((el) => el === document.activeElement)) return
    await page.keyboard.press(key)
  }
  await expect(target).toBeFocused()
}

function assertNetworkHygiene(api: FakeParticipantApi, appOrigin: string) {
  const forbidden = forbiddenParticipantRequests(api.browserRequests, appOrigin)
  expect(forbidden, 'no staff package, source, revision, manifest, stem, SoundFont or ZIP request').toEqual([])
  expect(api.nonProbeCalls('participant'), 'participants use no staff API').toEqual([])
  const thirdParty = api.browserRequests.filter((u) => {
    const url = new URL(u)
    if (url.protocol === 'data:' || url.protocol === 'blob:') return false
    return url.origin !== appOrigin && url.origin !== STORAGE_ORIGIN
  })
  expect(thirdParty, 'no third-party request').toEqual([])
  expect(api.unexpected).toEqual([])
}

test.describe('participant catalog', () => {
  let api: FakeParticipantApi

  test.beforeEach(async ({ context }) => {
    api = new FakeParticipantApi()
    await api.install(context, 'participant')
  })

  test('register, browse, play the latest package, keep favorites and history across a republish', async ({ page, baseURL }) => {
    test.setTimeout(REGISTRATION_TIMEOUT_MS + 90_000)
    await page.setViewportSize({ width: 1280, height: 900 })
    const historyFailure = { method: 'POST', path: `/v1/history/${NIGHT_CITY}`, status: 500 }
    const errors = watchErrors(page, [historyFailure])
    const email = 'singer@example.test'

    // 1. Registration with the bundled Worker/WASM proof-of-work.
    await register(page, email)
    await expect(page).toHaveURL(/\/catalog$/, { timeout: REGISTRATION_TIMEOUT_MS })
    await expect(page.getByRole('heading', { name: 'Каталог', level: 1 })).toBeVisible()
    expect(api.challenges).toHaveLength(1)
    expect(api.challenges[0].difficulty).toBe(18)
    expect(api.registrations).toHaveLength(1)
    const [registration] = api.registrations
    expect(registration.status).toBe(201)
    expect(registration.challenge_id).toBe(api.challenges[0].challenge_id)
    expect(isCanonicalNonce(registration.challenge, registration.nonce, 18)).toBe(true)
    expect(api.challenges[0].consumed).toBe(true)
    const user = api.userByEmail(email)!
    expect(user.role).toBe('participant')

    // 2. The first cursor page, then the second one.
    await expect(catalogRows(page)).toHaveCount(24)
    await page.getByRole('button', { name: 'Показать ещё' }).click()
    await expect(catalogRows(page)).toHaveCount(api.productionCount())
    await expect(page.getByRole('button', { name: 'Показать ещё' })).toHaveCount(0)
    const pages = api.catalogQueries()
    expect(pages[0].get('cursor')).toBeNull()
    expect(pages.at(-1)!.get('cursor')).toBeTruthy()

    // Search, filter and sort go through the server query.
    await page.getByLabel('Поиск').fill('НОЧ')
    await page.getByRole('button', { name: 'Найти' }).click()
    await expect(page).toHaveURL(/q=%D0%9D%D0%9E%D0%A7/)
    const nightTitles = api.expectedTitles({ q: 'ноч', sort: 'newest' })
    expect(nightTitles.length).toBeGreaterThan(2)
    await expect.poll(() => rowTitles(page)).toEqual(nightTitles)
    await page.getByLabel('Язык').selectOption('en')
    await expect.poll(() => rowTitles(page)).toEqual(api.expectedTitles({ q: 'ноч', language: 'en', sort: 'newest' }))
    await page.getByLabel('Язык').selectOption('')
    await page.getByLabel('Фонограмма').selectOption('demucs_no_vocals')
    await page.getByLabel('Сортировка').selectOption('title')
    const sorted = api.expectedTitles({ q: 'ноч', accompaniment_mode: 'demucs_no_vocals', sort: 'title' })
    expect(sorted.length).toBeGreaterThan(1)
    await expect.poll(() => rowTitles(page)).toEqual(sorted)
    const last = api.catalogQueries().at(-1)!
    expect(Object.fromEntries(last)).toMatchObject({ q: 'НОЧ', language: '', accompaniment_mode: 'demucs_no_vocals', sort: 'title', limit: '24' })

    // 3. The stable production URL plays real video with captions.
    await page.goto('/catalog')
    await catalogRows(page).getByRole('link', { name: 'Тестовая песня' }).click()
    await expect(page).toHaveURL(new RegExp(`/catalog/${STAR}$`))
    await expect(page.getByRole('heading', { name: 'Тестовая песня', level: 1 })).toBeVisible()
    const v1 = api.latestPackage(STAR)
    await expect(page.locator('video')).toHaveAttribute('src', new RegExp(`^${STORAGE_ORIGIN}/storage/final\\.mp4\\?X-Amz-Signature=e2e&pkg=${v1}&`))
    await expect(page.getByRole('region', { name: 'Субтитры' })).toContainText('Раз')
    await expectPlays(page)
    // Deterministic caption check: paused inside the first word (0-1 s).
    await page.locator('video').evaluate((v: HTMLVideoElement) => {
      v.pause()
      v.currentTime = 0.5
    })
    await expect(page.locator('[data-word][data-state="active"]')).toHaveText('Раз')
    await expect(page.getByText('историю обновить не удалось')).toHaveCount(0)

    // 4. Favorite and history.
    await page.getByRole('link', { name: '← Вернуться в каталог' }).click()
    await expect(recentSection(page).getByRole('link', { name: 'Тестовая песня' })).toBeVisible()
    const favorite = catalogRows(page).filter({ hasText: 'Тестовая песня' }).getByRole('button', { name: 'Избранное: Тестовая песня' })
    await favorite.click()
    await expect(favorite).toHaveAttribute('aria-pressed', 'true')
    await expect(favoritesSection(page).getByRole('link', { name: 'Тестовая песня' })).toBeVisible()
    expect(api.favoritesOf(email)).toEqual([STAR])
    expect(api.historyOf(email)).toEqual([STAR])

    // A failing history write does not stop playback of another opening.
    api.failNextHistoryOpen()
    await catalogRows(page).getByRole('link', { name: 'Ночной город' }).click()
    await expect(page).toHaveURL(new RegExp(`/catalog/${NIGHT_CITY}$`))
    await expect(page.getByText('Песня воспроизводится, но историю обновить не удалось.')).toBeVisible()
    await expectPlays(page)
    expect(errors.failures).toContainEqual(historyFailure)
    expect(api.historyOf(email)).toEqual([STAR])

    // 5. Republish v1 -> v2: the same stable URL now opens the new package.
    const v2 = api.republish(STAR)
    expect(v2).not.toBe(v1)
    await page.goto(`/catalog/${STAR}`)
    await expect(page.locator('video')).toHaveAttribute('src', new RegExp(`pkg=${v2}&`))
    await expect(page.getByRole('region', { name: 'Субтитры' })).toContainText('Снова')
    await expectPlays(page)
    const descriptors = api.playerDescriptors.filter((d) => d.production_id === STAR)
    expect(descriptors.at(0)!.package_id).toBe(v1)
    expect(descriptors.at(-1)!.package_id).toBe(v2)
    // Words always belong to the descriptor's package.
    for (const d of descriptors) expect(d.words_url).toContain(`/words/${d.package_id}.json`)
    expect(api.favoritesOf(email)).toEqual([STAR])
    expect(api.historyOf(email)).toEqual([STAR])
    await page.goto('/catalog')
    await expect(favoritesSection(page).getByRole('link', { name: 'Тестовая песня' })).toHaveAttribute('href', `/catalog/${STAR}`)
    await expect(recentSection(page).getByRole('link').first()).toHaveAttribute('href', `/catalog/${STAR}`)

    // 7. Only the participant surface and the two signed files were requested.
    assertNetworkHygiene(api, new URL(baseURL!).origin)
    expect(api.browserRequests.some((u) => u.startsWith(`${STORAGE_ORIGIN}/storage/final.mp4`))).toBe(true)
    expect(api.wordsRequests.length).toBeGreaterThan(0)
    expect(api.wordsRequests.every((r) => r.origin === new URL(baseURL!).origin)).toBe(true)
    expect(errors.unexpected()).toEqual([])
  })

  test('registration retries an invalid challenge and honours Retry-After on 429', async ({ page, baseURL }) => {
    test.setTimeout(2 * REGISTRATION_TIMEOUT_MS + 30_000)
    const rateLimited = { method: 'POST', path: '/v1/auth/register/challenge', status: 429 }
    const invalidChallenge = { method: 'POST', path: '/v1/auth/register', status: 400 }
    const errors = watchErrors(page, [rateLimited, invalidChallenge])
    api.rateLimitNextChallenge(4)
    await register(page, 'retry@example.test')

    // 429 with Retry-After: a countdown, then a retry becomes possible.
    await expect(page.getByRole('alert')).toHaveText(/Слишком много попыток\. Повторите через [1-4] с\./)
    await expect(page.getByRole('button', { name: 'Повторить позже' })).toBeDisabled()
    await expect(page.getByRole('button', { name: 'Повторить', exact: true })).toBeEnabled({ timeout: 10_000 })
    expect(errors.failures).toContainEqual(rateLimited)
    expect(api.challenges).toHaveLength(0)

    // The next challenge expires before it is used: invalid_challenge, then a fresh one succeeds.
    api.expireNextChallenge()
    await page.getByRole('button', { name: 'Повторить', exact: true }).click()
    await expect(page.getByRole('alert')).toHaveText('Проверка устарела. Повторите попытку.', { timeout: REGISTRATION_TIMEOUT_MS })
    await page.getByRole('button', { name: 'Повторить', exact: true }).click()
    await expect(page).toHaveURL(/\/catalog$/, { timeout: REGISTRATION_TIMEOUT_MS })

    expect(api.challenges).toHaveLength(2)
    expect(api.challenges[0].challenge_id).not.toBe(api.challenges[1].challenge_id)
    expect(api.registrations.map((r) => [r.challenge_id, r.status])).toEqual([
      [api.challenges[0].challenge_id, 400],
      [api.challenges[1].challenge_id, 201],
    ])
    for (const r of api.registrations) expect(isCanonicalNonce(r.challenge, r.nonce, 18)).toBe(true)
    // The expired challenge was refused without being consumed; the fresh one was consumed.
    expect(api.challenges.map((c) => c.consumed)).toEqual([false, true])
    expect(errors.failures).toContainEqual(invalidChallenge)
    expect(api.userByEmail('retry@example.test')?.role).toBe('participant')
    assertNetworkHygiene(api, new URL(baseURL!).origin)
    expect(errors.unexpected()).toEqual([])
  })

  test('history single delete and clear, then a forced password change keeps the library', async ({ page, baseURL }) => {
    test.setTimeout(120_000)
    await page.setViewportSize({ width: 1280, height: 900 })
    const gatedCatalog = { method: 'GET', path: '/v1/catalog', status: 403 }
    const wrongCurrent = { method: 'POST', path: '/v1/auth/password/change', status: 401 }
    const errors = watchErrors(page, [gatedCatalog, wrongCurrent])
    const email = 'library@example.test'
    const productions = api.productionIds()
    const [a, b, c] = [STAR, NIGHT_CITY, productions.find((id) => id !== STAR && id !== NIGHT_CITY)!]
    api.seedParticipant(email, PARTICIPANT_PASSWORD, { favorites: [a], history: [c, b, a] })
    await login(page, email, PARTICIPANT_PASSWORD)
    await expect(page).toHaveURL(/\/catalog$/)
    const recent = recentSection(page)
    await expect(recent.getByRole('listitem')).toHaveCount(3)

    // Single delete with confirmation; Escape cancels.
    const titleB = api.titleOf(b)
    await recent.getByRole('button', { name: `Удалить из истории: ${titleB}` }).click()
    const confirmDelete = page.getByRole('group', { name: `Удалить «${titleB}» из истории?` })
    await expect(confirmDelete.getByRole('button', { name: 'Подтвердить удаление' })).toBeFocused()
    await page.keyboard.press('Escape')
    await expect(confirmDelete).toHaveCount(0)
    await expect(recent.getByRole('button', { name: `Удалить из истории: ${titleB}` })).toBeFocused()
    await recent.getByRole('button', { name: `Удалить из истории: ${titleB}` }).click()
    await confirmDelete.getByRole('button', { name: 'Подтвердить удаление' }).click()
    await expect(recent.getByRole('listitem')).toHaveCount(2)
    expect(api.historyOf(email)).toEqual([c, a])

    // Clear everything.
    await recent.getByRole('button', { name: 'Очистить историю' }).click()
    await page.getByRole('group', { name: 'Очистить всю историю открытий?' }).getByRole('button', { name: 'Подтвердить очистку' }).click()
    await expect(recent.getByText('История открытий пока пуста.')).toBeVisible()
    expect(api.historyOf(email)).toEqual([])
    expect(api.favoritesOf(email)).toEqual([a])

    // An administrator resets the password: the session ends, the temporary password forces a change.
    const temporary = 'Temporary-Pass-0001'
    api.adminResetPassword(email, temporary)
    await page.reload()
    await expect(page).toHaveURL(/\/login$/)
    await login(page, email, temporary)
    await expect(page).toHaveURL(/\/account\/password$/)
    await page.goto('/catalog')
    await expect(page).toHaveURL(/\/account\/password$/)
    const gated = await page.evaluate(async () => (await fetch('/v1/catalog?q=&language=&accompaniment_mode=&sort=newest&limit=24')).status)
    expect(gated).toBe(403)
    expect(errors.failures).toContainEqual(gatedCatalog)
    await page.getByLabel('Текущий пароль').fill('wrong-password-0000')
    await page.getByLabel('Новый пароль').fill('Final-Password-0001')
    await page.getByRole('button', { name: 'Сменить пароль' }).click()
    await expect(page.getByRole('alert')).toHaveText('Текущий пароль неверен. Повторите попытку.')
    expect(errors.failures).toContainEqual(wrongCurrent)
    await page.getByLabel('Текущий пароль').fill(temporary)
    await page.getByRole('button', { name: 'Сменить пароль' }).click()
    await expect(page).toHaveURL(/\/catalog$/)
    await expect(favoritesSection(page).getByRole('link', { name: 'Тестовая песня' })).toBeVisible()
    expect(api.userByEmail(email)?.must_change_password).toBe(false)
    expect(api.favoritesOf(email)).toEqual([a])

    assertNetworkHygiene(api, new URL(baseURL!).origin)
    expect(errors.unexpected()).toEqual([])
  })

  test('catalog, library and player work from the keyboard', async ({ page, baseURL }) => {
    await page.setViewportSize({ width: 1280, height: 900 })
    const errors = watchErrors(page)
    const email = 'keys@example.test'
    api.seedParticipant(email, PARTICIPANT_PASSWORD)
    await login(page, email, PARTICIPANT_PASSWORD)
    await expect(page).toHaveURL(/\/catalog$/)
    // Reload only once nothing is in flight (WebKit reports aborted fetches as
    // page errors), so the keyboard walk starts from a fresh document.
    const settled = async () => {
      await expect(catalogRows(page)).toHaveCount(24)
      await expect(page.getByText('История открытий пока пуста.')).toBeVisible()
      await expect(page.getByText('Добавьте песни в избранное.')).toBeVisible()
    }
    await settled()
    await page.goto('/catalog')
    await settled()

    // The skip link is the first stop and moves focus to the main content.
    await page.keyboard.press('Tab')
    await expect(page.getByRole('link', { name: 'К содержимому' })).toBeFocused()
    await page.keyboard.press('Enter')
    await expect(page.locator('#main')).toBeFocused()

    await tabTo(page, page.getByLabel('Поиск'))
    await page.keyboard.type('Тестовая')
    await page.keyboard.press('Enter')
    await expect(catalogRows(page)).toHaveCount(1)

    const favorite = catalogRows(page).getByRole('button', { name: 'Избранное: Тестовая песня' })
    await tabTo(page, favorite)
    await page.keyboard.press('Space')
    await expect(favorite).toHaveAttribute('aria-pressed', 'true')
    expect(api.favoritesOf(email)).toEqual([STAR])

    await tabTo(page, catalogRows(page).getByRole('link', { name: 'Тестовая песня' }), 'Shift+Tab')
    await page.keyboard.press('Enter')
    await expect(page).toHaveURL(new RegExp(`/catalog/${STAR}$`))
    await expect.poll(() => page.locator('video').evaluate((v: HTMLVideoElement) => v.readyState), { timeout: 15_000 }).toBeGreaterThanOrEqual(1)
    const play = page.getByRole('button', { name: 'Воспроизвести' })
    await tabTo(page, play)
    await page.keyboard.press('Enter')
    await expect.poll(() => videoTime(page), { timeout: 15_000 }).toBeGreaterThan(0.3)
    await expect(page.getByRole('button', { name: 'Пауза' })).toBeFocused()

    assertNetworkHygiene(api, new URL(baseURL!).origin)
    expect(errors.unexpected()).toEqual([])
  })

  for (const width of [360, 768, 1440]) {
    test(`catalog and player fit a ${width}px viewport`, async ({ page, baseURL }) => {
      await page.setViewportSize({ width, height: 800 })
      const errors = watchErrors(page)
      const email = `layout-${width}@example.test`
      api.seedParticipant(email, PARTICIPANT_PASSWORD, { favorites: [STAR], history: [STAR, NIGHT_CITY] })
      await login(page, email, PARTICIPANT_PASSWORD)
      await expect(catalogRows(page)).toHaveCount(24)
      await expect(favoritesSection(page).getByRole('listitem')).toHaveCount(1)
      const overflow = () => page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)
      expect(await overflow()).toBeLessThanOrEqual(0)

      await page.goto(`/catalog/${STAR}`)
      const video = page.locator('video')
      await expect.poll(() => video.evaluate((v: HTMLVideoElement) => v.readyState), { timeout: 15_000 }).toBeGreaterThanOrEqual(1)
      await expect(page.getByRole('region', { name: 'Субтитры' })).toContainText('Раз')
      expect(await overflow()).toBeLessThanOrEqual(0)
      const box = await video.boundingBox()
      expect(box).not.toBeNull()
      // 320x180 source: the element keeps 16:9 inside the viewport.
      expect(box!.width / box!.height).toBeCloseTo(16 / 9, 1)
      expect(box!.x).toBeGreaterThanOrEqual(0)
      expect(box!.x + box!.width).toBeLessThanOrEqual(width)
      const captions = await page.getByRole('region', { name: 'Субтитры' }).boundingBox()
      expect(captions!.x + captions!.width).toBeLessThanOrEqual(width)

      assertNetworkHygiene(api, new URL(baseURL!).origin)
      expect(errors.unexpected()).toEqual([])
    })
  }
})
