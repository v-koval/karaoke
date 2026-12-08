import { expect, test, type Page } from '@playwright/test'
import {
  ADMIN_EMAIL,
  ADMIN_PASSWORD,
  EDITOR_EMAIL,
  EDITOR_PASSWORD,
  FakeParticipantApi,
  NIGHT_CITY,
  PARTICIPANT_PASSWORD,
  STAR,
} from './support/fakeParticipantApi'

// Participant administration against the production build and the stateful
// participant fake: an administrator and a participant work in separate
// browser contexts (separate sessions) against the same fake server state.

/**
 * Page errors and console errors. The anonymous session probe (GET
 * /v1/auth/me answered 401 before login) is expected and not collected.
 */
function watchErrors(page: Page) {
  const errors: string[] = []
  page.on('pageerror', (err) => errors.push(`pageerror: ${err.message}`))
  page.on('console', (msg) => {
    if (msg.type() !== 'error') return
    const at = msg.location().url
    if (/\b401\b/.test(msg.text()) && at && new URL(at).pathname === '/v1/auth/me') return
    errors.push(`console: ${msg.text()} (${at})`)
  })
  return errors
}

async function login(page: Page, email: string, password: string) {
  await page.goto('/login')
  await page.getByLabel('Электронная почта').fill(email)
  await page.getByLabel('Пароль').fill(password)
  await page.getByRole('button', { name: 'Войти' }).click()
}

const favoritesSection = (page: Page) => page.locator('section', { has: page.getByRole('heading', { name: 'Избранное' }) })
const recentSection = (page: Page) => page.locator('section', { has: page.getByRole('heading', { name: 'Недавние' }) })

/** Status codes of direct admin API calls made with this page's session and CSRF token. */
async function adminApiStatuses(page: Page, participantId: string): Promise<number[]> {
  return page.evaluate(async (id) => {
    const csrf = decodeURIComponent(/(?:^|;\s*)karaoke_csrf=([^;]*)/.exec(document.cookie)?.[1] ?? '')
    const headers = { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf }
    const list = await fetch('/v1/admin/participants')
    const patch = await fetch(`/v1/admin/participants/${id}`, { method: 'PATCH', headers, body: JSON.stringify({ active: false }) })
    const reset = await fetch(`/v1/admin/participants/${id}/password-reset`, {
      method: 'POST', headers, body: JSON.stringify({ new_temporary_password: 'Escalated-Pass-01' }),
    })
    return [list.status, patch.status, reset.status]
  }, participantId)
}

test('admin lists, disables, enables and resets participants; sessions end and the temporary password gates', async ({ page, browser, baseURL }) => {
  // Two browser contexts and many server round trips: more than the 60 s default on a loaded host.
  test.setTimeout(120_000)
  await page.setViewportSize({ width: 1280, height: 900 })
  const api = new FakeParticipantApi()
  const older = api.seedParticipant('older@example.test', PARTICIPANT_PASSWORD, { createdAt: '2026-12-01T09:00:00Z' })
  const singer = api.seedParticipant('singer@example.test', PARTICIPANT_PASSWORD, {
    createdAt: '2026-12-02T09:00:00Z', favorites: [STAR], history: [NIGHT_CITY, STAR],
  })
  await api.install(page.context())
  const adminErrors = watchErrors(page)

  const participantContext = await browser.newContext({ baseURL })
  await api.install(participantContext)
  const participant = await participantContext.newPage()
  await participant.setViewportSize({ width: 1280, height: 900 })
  const participantErrors = watchErrors(participant)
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
  expect(api.unexpected).toEqual([])
  expect(adminErrors).toEqual([])
  expect(participantErrors.filter((e) => !/\b(401|403)\b/.test(e))).toEqual([])
  await participantContext.close()
})

test('editors and participants are denied participant administration', async ({ page, browser, baseURL }) => {
  test.setTimeout(120_000)
  await page.setViewportSize({ width: 1280, height: 900 })
  const api = new FakeParticipantApi()
  const target = api.seedParticipant('target@example.test', PARTICIPANT_PASSWORD)
  await api.install(page.context())

  // Editor: no navigation entry, a denial page, and 403 from every admin route.
  await login(page, EDITOR_EMAIL, EDITOR_PASSWORD)
  await expect(page).toHaveURL(/\/productions$/)
  await expect(page.getByRole('navigation', { name: 'Основная навигация' })).toBeVisible()
  await expect(page.getByRole('link', { name: 'Участники' })).toHaveCount(0)
  await page.goto('/admin/participants')
  await expect(page.getByRole('alert')).toHaveText('Нет доступа: требуется роль администратора.')
  expect(await adminApiStatuses(page, target)).toEqual([403, 403, 403])

  // Participant: the same, and staff pages are refused too.
  const participantContext = await browser.newContext({ baseURL })
  await api.install(participantContext)
  const participant = await participantContext.newPage()
  await login(participant, 'target@example.test', PARTICIPANT_PASSWORD)
  await expect(participant).toHaveURL(/\/catalog$/)
  await expect(participant.getByRole('link', { name: 'Участники' })).toHaveCount(0)
  await participant.goto('/admin/participants')
  await expect(participant.getByRole('alert')).toHaveText('Нет доступа: требуется роль администратора.')
  await participant.goto('/productions')
  await expect(participant.getByRole('alert')).toHaveText('Нет доступа: требуется роль администратора или редактора.')
  expect(await adminApiStatuses(participant, target)).toEqual([403, 403, 403])

  // Nothing changed, and the UI never asked for the list on behalf of a non-admin.
  expect(api.userByEmail('target@example.test')).toMatchObject({ active: true, must_change_password: false })
  expect(api.resets).toEqual([])
  const uiListRequests = api.handled.filter((r) => r === 'GET /v1/admin/participants')
  expect(uiListRequests).toHaveLength(2) // only the two direct calls above
  expect(api.unexpected).toEqual([])
  await participantContext.close()
})
