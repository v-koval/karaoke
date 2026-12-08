import { expect, test, type Browser, type BrowserContextOptions, type Page, type TestInfo } from '@playwright/test'
import {
  ADMIN_EMAIL,
  ADMIN_PASSWORD,
  EDITOR_EMAIL,
  EDITOR_PASSWORD,
  FakeParticipantApi,
  NIGHT_CITY,
  PARTICIPANT_PASSWORD,
  PROBE_HEADER,
  STAFF_API_LINE,
  STAR,
  login,
  watchErrors,
  type ExpectedFailure,
} from './support/fakeParticipantApi'

// Participant administration against the production build and the stateful
// participant fake: an administrator and a participant work in separate
// browser contexts (separate sessions) against the same fake server state.

const favoritesSection = (page: Page) => page.locator('section', { has: page.getByRole('heading', { name: 'Избранное' }) })
const recentSection = (page: Page) => page.locator('section', { has: page.getByRole('heading', { name: 'Недавние' }) })

/** An extra context with this project's device options (the `page` fixture's context gets them from the config). */
async function newProjectContext(browser: Browser, testInfo: TestInfo, baseURL: string | undefined) {
  const use = testInfo.project.use
  const options: BrowserContextOptions = {
    baseURL, viewport: use.viewport, userAgent: use.userAgent, deviceScaleFactor: use.deviceScaleFactor,
    isMobile: use.isMobile, hasTouch: use.hasTouch, locale: use.locale, timezoneId: use.timezoneId,
  }
  return browser.newContext(options)
}

/** The direct admin API calls adminApiStatuses makes (marked as probes for the fake). */
function adminProbeFailures(participantId: string, status: number): ExpectedFailure[] {
  return [
    { method: 'GET', path: '/v1/admin/participants', status },
    { method: 'PATCH', path: `/v1/admin/participants/${participantId}`, status },
    { method: 'POST', path: `/v1/admin/participants/${participantId}/password-reset`, status },
  ]
}

/** Status codes of deliberate direct admin API calls made with this page's session and CSRF token. */
async function adminApiStatuses(page: Page, participantId: string): Promise<number[]> {
  return page.evaluate(async ({ id, probe }) => {
    const csrf = decodeURIComponent(/(?:^|;\s*)karaoke_csrf=([^;]*)/.exec(document.cookie)?.[1] ?? '')
    const headers = { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf, [probe]: '1' }
    const list = await fetch('/v1/admin/participants', { headers: { [probe]: '1' } })
    const patch = await fetch(`/v1/admin/participants/${id}`, { method: 'PATCH', headers, body: JSON.stringify({ active: false }) })
    const reset = await fetch(`/v1/admin/participants/${id}/password-reset`, {
      method: 'POST', headers, body: JSON.stringify({ new_temporary_password: 'Escalated-Pass-01' }),
    })
    return [list.status, patch.status, reset.status]
  }, { id: participantId, probe: PROBE_HEADER })
}

test('admin lists, disables, enables and resets participants; sessions end and the temporary password gates', async ({ page, browser, baseURL }, testInfo) => {
  // Two browser contexts and many server round trips: more than the 60 s default on a loaded host.
  test.setTimeout(120_000)
  await page.setViewportSize({ width: 1280, height: 900 })
  const api = new FakeParticipantApi()
  const older = api.seedParticipant('older@example.test', PARTICIPANT_PASSWORD, { createdAt: '2026-12-01T09:00:00Z' })
  const singer = api.seedParticipant('singer@example.test', PARTICIPANT_PASSWORD, {
    createdAt: '2026-12-02T09:00:00Z', favorites: [STAR], history: [NIGHT_CITY, STAR],
  })
  await api.install(page.context(), 'admin')
  const adminErrors = watchErrors(page)

  const participantContext = await newProjectContext(browser, testInfo, baseURL)
  try {
    await api.install(participantContext, 'participant')
    const participant = await participantContext.newPage()
    await participant.setViewportSize({ width: 1280, height: 900 })
    const failedLogin = { method: 'POST', path: '/v1/auth/login', status: 401 }
    const participantErrors = watchErrors(participant, [failedLogin])
    await login(participant, 'singer@example.test', PARTICIPANT_PASSWORD)
    await expect(participant).toHaveURL(/\/catalog$/)
    await expect(favoritesSection(participant).getByRole('link', { name: 'Тестовая песня' })).toBeVisible()

    // The administrator's list: newest first, only account fields.
    await login(page, ADMIN_EMAIL, ADMIN_PASSWORD)
    await expect(page).toHaveURL(/\/productions$/)
    await page.getByRole('link', { name: 'Участники' }).click()
    await expect(page).toHaveURL(/\/admin\/participants$/)
    const rows = page.locator('tbody tr')
    await expect(rows).toHaveCount(2)
    await expect(rows.nth(0).getByRole('rowheader')).toHaveText('singer@example.test')
    await expect(rows.nth(1).getByRole('rowheader')).toHaveText('older@example.test')
    const singerRow = rows.filter({ hasText: 'singer@example.test' })
    await expect(singerRow).toContainText('Активен')
    await expect(singerRow).toContainText('Не требуется')
    expect(Object.keys(api.lastParticipantList()[0]).sort()).toEqual(['active', 'created_at', 'email', 'id', 'must_change_password'])

    // Disable: the open participant session is revoked and login fails generically.
    await singerRow.getByRole('button', { name: 'Отключить' }).click()
    await expect(singerRow).toContainText('Отключён')
    await expect(page.getByRole('status').filter({ hasText: 'singer@example.test отключён' })).toBeVisible()
    expect(api.userByEmail('singer@example.test')?.active).toBe(false)
    expect(api.sessionsOf('singer@example.test')).toBe(0)
    await participant.reload()
    await expect(participant).toHaveURL(/\/login$/)
    await login(participant, 'singer@example.test', PARTICIPANT_PASSWORD)
    await expect(participant.getByRole('alert')).toHaveText('Неверный адрес электронной почты или пароль.')
    expect(api.loginStatuses.at(-1)).toEqual({ email: 'singer@example.test', status: 401, code: 'invalid_credentials' })
    expect(participantErrors.failures).toContainEqual(failedLogin)

    // Enable: the same password works again and the library is intact.
    await singerRow.getByRole('button', { name: 'Включить' }).click()
    await expect(singerRow).toContainText('Активен')
    await login(participant, 'singer@example.test', PARTICIPANT_PASSWORD)
    await expect(participant).toHaveURL(/\/catalog$/)
    await expect(recentSection(participant).getByRole('listitem')).toHaveCount(2)

    // Reset: the dialog validates, shows the temporary password once, and forgets it.
    const resetButton = singerRow.getByRole('button', { name: 'Сбросить пароль' })
    await resetButton.click()
    const dialog = page.getByRole('dialog', { name: 'Сброс пароля участника' })
    await expect(dialog).toContainText('singer@example.test')
    const input = dialog.getByLabel('Временный пароль')
    await expect(input).toBeFocused()
    await input.fill('short')
    await dialog.getByRole('button', { name: 'Сбросить пароль' }).click()
    await expect(dialog.getByRole('alert')).toHaveText('Пароль должен содержать от 12 до 128 символов.')
    expect(api.resets).toHaveLength(0)
    const temporary = 'Temporary-Pass-4242'
    await input.fill(temporary)
    await dialog.getByRole('button', { name: 'Сбросить пароль' }).click()
    await expect(dialog.locator('code')).toHaveText(temporary)
    await expect(dialog.locator('code')).toBeFocused()
    await expect(dialog.getByRole('status')).toContainText('Пароль показан только один раз')
    await expect(singerRow).toContainText('Требуется')
    expect(api.resets).toEqual([{ id: singer, status: 200 }])
    await dialog.getByRole('button', { name: 'Закрыть' }).click()
    await expect(dialog).toHaveCount(0)
    await expect(resetButton).toBeFocused()
    await expect(page.getByText(temporary)).toHaveCount(0)
    expect(await page.content()).not.toContain(temporary)
    // Reopening starts empty; Escape closes and returns focus.
    await resetButton.click()
    await expect(dialog.getByLabel('Временный пароль')).toHaveValue('')
    await expect(dialog.locator('code')).toHaveCount(0)
    await page.keyboard.press('Escape')
    await expect(dialog).toHaveCount(0)
    await expect(resetButton).toBeFocused()

    // The participant's session was revoked by the reset; the temporary password gates every page.
    await participant.reload()
    await expect(participant).toHaveURL(/\/login$/)
    await login(participant, 'singer@example.test', PARTICIPANT_PASSWORD)
    await expect(participant.getByRole('alert')).toHaveText('Неверный адрес электронной почты или пароль.')
    await login(participant, 'singer@example.test', temporary)
    await expect(participant).toHaveURL(/\/account\/password$/)
    for (const path of ['/catalog', `/catalog/${STAR}`, '/']) {
      await participant.goto(path)
      await expect(participant).toHaveURL(/\/account\/password$/)
    }
    await participant.getByLabel('Текущий пароль').fill(temporary)
    await participant.getByLabel('Новый пароль').fill('Final-Password-4242')
    await participant.getByRole('button', { name: 'Сменить пароль' }).click()
    await expect(participant).toHaveURL(/\/catalog$/)
    await expect(favoritesSection(participant).getByRole('link', { name: 'Тестовая песня' })).toBeVisible()
    await expect(recentSection(participant).getByRole('listitem')).toHaveCount(2)
    expect(api.favoritesOf('singer@example.test')).toEqual([STAR])
    expect(api.historyOf('singer@example.test')).toEqual([NIGHT_CITY, STAR])

    // The administrator sees the completed change after reloading.
    await page.reload()
    await expect(page.locator('tbody tr').filter({ hasText: 'singer@example.test' })).toContainText('Не требуется')
    await expect(page.locator('tbody tr').filter({ hasText: 'older@example.test' })).toContainText('Активен')
    expect(api.userByEmail('older@example.test')?.id).toBe(older)

    // The temporary password crossed the wire only in the reset request and its response.
    expect(api.requestBodiesContaining(temporary)).toEqual([
      `POST /v1/admin/participants/${singer}/password-reset`,
      'POST /v1/auth/login',
      'POST /v1/auth/password/change',
    ])
    expect(api.nonProbeCalls('participant'), 'the participant UI uses no staff API').toEqual([])
    expect(api.unexpected).toEqual([])
    expect(adminErrors.unexpected()).toEqual([])
    expect(participantErrors.unexpected()).toEqual([])
  } finally {
    await participantContext.close()
  }
})

test('editors and participants are denied participant administration', async ({ page, browser, baseURL }, testInfo) => {
  test.setTimeout(120_000)
  await page.setViewportSize({ width: 1280, height: 900 })
  const api = new FakeParticipantApi()
  const target = api.seedParticipant('target@example.test', PARTICIPANT_PASSWORD)
  await api.install(page.context(), 'editor')
  const probes = adminProbeFailures(target, 403)

  // Editor: no navigation entry, a denial page, and 403 from every admin route.
  const editorErrors = watchErrors(page, probes)
  await login(page, EDITOR_EMAIL, EDITOR_PASSWORD)
  await expect(page).toHaveURL(/\/productions$/)
  await expect(page.getByRole('navigation', { name: 'Основная навигация' })).toBeVisible()
  await expect(page.getByRole('link', { name: 'Участники' })).toHaveCount(0)
  await page.goto('/admin/participants')
  await expect(page.getByRole('alert')).toHaveText('Нет доступа: требуется роль администратора.')
  expect(await adminApiStatuses(page, target)).toEqual([403, 403, 403])
  for (const probe of probes) expect(editorErrors.failures).toContainEqual(probe)

  // Participant: the same, and staff pages are refused too.
  const participantContext = await newProjectContext(browser, testInfo, baseURL)
  try {
    await api.install(participantContext, 'participant')
    const participant = await participantContext.newPage()
    const participantErrors = watchErrors(participant, probes)
    await login(participant, 'target@example.test', PARTICIPANT_PASSWORD)
    await expect(participant).toHaveURL(/\/catalog$/)
    await expect(participant.getByRole('link', { name: 'Участники' })).toHaveCount(0)
    await participant.goto('/admin/participants')
    await expect(participant.getByRole('alert')).toHaveText('Нет доступа: требуется роль администратора.')
    await participant.goto('/productions')
    await expect(participant.getByRole('alert')).toHaveText('Нет доступа: требуется роль администратора или редактора.')
    expect(await adminApiStatuses(participant, target)).toEqual([403, 403, 403])
    for (const probe of probes) expect(participantErrors.failures).toContainEqual(probe)

    // Nothing changed, and apart from the probes no UI request reached an admin route
    // (editors legitimately load their /v1/productions landing page), nor, for
    // the participant, any staff API at all.
    expect(api.userByEmail('target@example.test')).toMatchObject({ active: true, must_change_password: false })
    expect(api.resets).toEqual([])
    expect(api.nonProbeCalls('editor', /^\S+ \/v1\/admin(\/|$)/)).toEqual([])
    expect(api.nonProbeCalls('participant', STAFF_API_LINE)).toEqual([])
    expect(api.handled.filter((h) => h.probe).map((h) => `${h.context} ${h.line}`)).toEqual([
      'editor GET /v1/admin/participants',
      `editor PATCH /v1/admin/participants/${target}`,
      `editor POST /v1/admin/participants/${target}/password-reset`,
      'participant GET /v1/admin/participants',
      `participant PATCH /v1/admin/participants/${target}`,
      `participant POST /v1/admin/participants/${target}/password-reset`,
    ])
    expect(api.unexpected).toEqual([])
    expect(editorErrors.unexpected()).toEqual([])
    expect(participantErrors.unexpected()).toEqual([])
  } finally {
    await participantContext.close()
  }
})
