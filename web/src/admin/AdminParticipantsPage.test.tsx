import { act, fireEvent, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import { routes } from '../App'
import { participantAccount } from '../test/adminFixtures'
import { callsTo, json, stubFetch } from '../test/fetchRoutes'
import { adminUser, renderWithAuth } from '../test/participantFixtures'
import { AdminParticipantsPage } from './AdminParticipantsPage'

const LIST = 'GET /v1/admin/participants'
const LIST_PATH = '/v1/admin/participants'
const PATCH = 'PATCH /v1/admin/participants/user-1'
const PATCH_PATH = '/v1/admin/participants/user-1'

function deferred() {
  let resolve!: (response: Response) => void
  const promise = new Promise<Response>((r) => (resolve = r))
  return { promise, resolve }
}

function libraryCalls(fetchMock: ReturnType<typeof stubFetch>) {
  return fetchMock.mock.calls.filter(([url]) => /\/v1\/(favorites|history)/.test(String(url)))
}

describe('AdminParticipantsPage', () => {
  it('renders only email, active state, forced-change state and created date', async () => {
    const fetchMock = stubFetch({
      [LIST]: {
        status: 200,
        body: {
          items: [
            participantAccount(),
            participantAccount({
              id: 'user-2',
              email: 'second@example.com',
              active: false,
              must_change_password: true,
              created_at: '2026-12-01T08:30:00Z',
            }),
          ],
        },
      },
    })
    renderWithAuth(<AdminParticipantsPage />, adminUser())

    expect(await screen.findByRole('heading', { name: 'Участники' })).toBeInTheDocument()
    const first = (await screen.findByText('person@example.com')).closest('tr')!
    expect(within(first).getByText('Активен')).toBeInTheDocument()
    expect(within(first).getByText('Не требуется')).toBeInTheDocument()
    expect(within(first).getByText(new Date('2026-12-03T10:00:00Z').toLocaleString('ru-RU'))).toBeInTheDocument()
    const second = screen.getByText('second@example.com').closest('tr')!
    expect(within(second).getByText('Отключён')).toBeInTheDocument()
    expect(within(second).getByText('Требуется')).toBeInTheDocument()
    expect(within(second).getByRole('button', { name: 'Включить' })).toBeInTheDocument()
    expect(screen.queryByText('user-1')).not.toBeInTheDocument()
    expect(callsTo(fetchMock, 'GET', LIST_PATH)).toHaveLength(1)
    expect(libraryCalls(fetchMock)).toHaveLength(0)
  })

  it('never renders favorites, history or other fields smuggled into the response', async () => {
    const fetchMock = stubFetch({
      [LIST]: {
        status: 200,
        body: {
          items: [
            {
              ...participantAccount(),
              favorites: [{ title: 'Private favorite song' }],
              history: [{ title: 'Private history song' }],
              password_hash: '$argon2id$private',
            },
          ],
        },
      },
    })
    const { container } = renderWithAuth(<AdminParticipantsPage />, adminUser())
    expect(await screen.findByText('person@example.com')).toBeInTheDocument()
    expect(container).not.toHaveTextContent(/Private|argon2id/)
    expect(libraryCalls(fetchMock)).toHaveLength(0)
  })

  it('shows an empty state', async () => {
    stubFetch({ [LIST]: { status: 200, body: { items: [] } } })
    renderWithAuth(<AdminParticipantsPage />, adminUser())
    expect(await screen.findByText('Участников пока нет.')).toBeInTheDocument()
  })

  it('shows loading, a generic list error and retries', async () => {
    const first = deferred()
    const fetchMock = stubFetch({
      [LIST]: [() => first.promise, { status: 200, body: { items: [participantAccount()] } }],
    })
    renderWithAuth(<AdminParticipantsPage />, adminUser())

    expect(screen.getByRole('status')).toHaveTextContent('Загрузка участников…')
    await act(async () => first.resolve(json(500, { code: 'internal_error', message: 'pq: private detail' })))
    expect(await screen.findByRole('alert')).toHaveTextContent('Не удалось загрузить участников.')
    expect(screen.queryByText(/private detail/)).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Повторить' }))
    expect(await screen.findByText('person@example.com')).toBeInTheDocument()
    expect(callsTo(fetchMock, 'GET', LIST_PATH)).toHaveLength(2)
  })

  it.each([
    [401, 'unauthenticated'],
    [403, 'account_disabled'],
  ])('expires the session when the list answers %s %s', async (status, code) => {
    stubFetch({ [LIST]: { status, body: { code, message: 'private' } } })
    const { auth } = renderWithAuth(<AdminParticipantsPage />, adminUser())
    await vi.waitFor(() => expect(auth.expire).toHaveBeenCalledTimes(1))
    expect(screen.queryByText('private')).not.toBeInTheDocument()
  })

  it('reports a role 403 on the list without expiring the session', async () => {
    stubFetch({ [LIST]: { status: 403, body: { code: 'forbidden', message: 'private' } } })
    const { auth } = renderWithAuth(<AdminParticipantsPage />, adminUser())
    expect(await screen.findByRole('alert')).toHaveTextContent('Недостаточно прав.')
    expect(auth.expire).not.toHaveBeenCalled()
  })

  it('updates active state only after server confirmation', async () => {
    const fetchMock = stubFetch({
      [LIST]: { status: 200, body: { items: [participantAccount({ active: true })] } },
      [PATCH]: { status: 204 },
    })
    renderWithAuth(<AdminParticipantsPage />, adminUser())
    fireEvent.click(await screen.findByRole('button', { name: 'Отключить' }))
    expect(await screen.findByText('Отключён')).toBeInTheDocument()
    expect(JSON.parse(String(fetchMock.mock.calls.at(-1)?.[1]?.body))).toEqual({ active: false })
  })

  it('keeps the row unchanged and blocks duplicates while a disable is pending', async () => {
    const pending = deferred()
    const fetchMock = stubFetch({
      [LIST]: { status: 200, body: { items: [participantAccount({ active: true })] } },
      [PATCH]: () => pending.promise,
    })
    renderWithAuth(<AdminParticipantsPage />, adminUser())
    const toggle = await screen.findByRole('button', { name: 'Отключить' })
    toggle.focus()
    fireEvent.click(toggle)

    const busy = screen.getByRole('button', { name: 'Отключение…' })
    expect(busy).toBe(toggle)
    expect(busy).toHaveAttribute('aria-disabled', 'true')
    expect(busy).toHaveFocus()
    expect(screen.getByRole('button', { name: 'Сбросить пароль' })).toBeDisabled()
    expect(screen.getByText('Активен')).toBeInTheDocument()
    fireEvent.click(busy)
    expect(callsTo(fetchMock, 'PATCH', PATCH_PATH)).toHaveLength(1)

    await act(async () => pending.resolve(new Response(null, { status: 204 })))
    expect(await screen.findByText('Отключён')).toBeInTheDocument()
    const enable = screen.getByRole('button', { name: 'Включить' })
    expect(enable).toBe(toggle)
    expect(enable).toBeEnabled()
    expect(enable).not.toHaveAttribute('aria-disabled', 'true')
    expect(enable).toHaveFocus()
    expect(screen.getByRole('status')).toHaveTextContent('person@example.com отключён')
  })

  it('describes both row buttons by the row email', async () => {
    stubFetch({ [LIST]: { status: 200, body: { items: [participantAccount()] } } })
    renderWithAuth(<AdminParticipantsPage />, adminUser())
    for (const name of ['Отключить', 'Сбросить пароль']) {
      expect(await screen.findByRole('button', { name })).toHaveAccessibleDescription('person@example.com')
    }
  })

  it('announces an enabled participant politely', async () => {
    stubFetch({
      [LIST]: { status: 200, body: { items: [participantAccount({ active: false })] } },
      [PATCH]: { status: 204 },
    })
    renderWithAuth(<AdminParticipantsPage />, adminUser())
    fireEvent.click(await screen.findByRole('button', { name: 'Включить' }))
    expect(await screen.findByText('person@example.com включён')).toBeInTheDocument()
    expect(screen.getByRole('status')).toHaveAttribute('aria-live', 'polite')
  })

  it('removes a participant that answers 404 to a toggle and moves focus to the heading', async () => {
    stubFetch({
      [LIST]: {
        status: 200,
        body: { items: [participantAccount(), participantAccount({ id: 'user-2', email: 'second@example.com' })] },
      },
      [PATCH]: { status: 404, body: { code: 'not_found', message: 'private' } },
    })
    renderWithAuth(<AdminParticipantsPage />, adminUser())
    const row = (await screen.findByText('person@example.com')).closest('tr')!
    const toggle = within(row).getByRole('button', { name: 'Отключить' })
    toggle.focus()
    fireEvent.click(toggle)

    expect(await screen.findByRole('status')).toHaveTextContent(
      'person@example.com больше не найден и убран из списка.',
    )
    expect(screen.queryByRole('cell', { name: 'person@example.com' })).not.toBeInTheDocument()
    expect(screen.queryByRole('rowheader', { name: 'person@example.com' })).not.toBeInTheDocument()
    expect(screen.getByText('second@example.com')).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Участники' })).toHaveFocus()
    expect(screen.queryByText('private')).not.toBeInTheDocument()
  })

  it('reports a rate-limited toggle with the participant email and the Retry-After delay', async () => {
    stubFetch({
      [LIST]: { status: 200, body: { items: [participantAccount()] } },
      [PATCH]: () =>
        new Response(JSON.stringify({ code: 'rate_limited', message: 'private' }), {
          status: 429,
          headers: { 'Content-Type': 'application/json', 'Retry-After': '90' },
        }),
    })
    renderWithAuth(<AdminParticipantsPage />, adminUser())
    fireEvent.click(await screen.findByRole('button', { name: 'Отключить' }))
    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('person@example.com')
    expect(alert).toHaveTextContent('Слишком много запросов. Повторите через 90 с.')
    expect(screen.getByText('Активен')).toBeInTheDocument()
  })

  it('ignores a toggle that settles after the page unmounts', async () => {
    const errors = vi.spyOn(console, 'error').mockImplementation(() => {})
    const pending = deferred()
    stubFetch({
      [LIST]: { status: 200, body: { items: [participantAccount()] } },
      [PATCH]: () => pending.promise,
    })
    const { auth, unmount } = renderWithAuth(<AdminParticipantsPage />, adminUser())
    fireEvent.click(await screen.findByRole('button', { name: 'Отключить' }))
    unmount()

    await act(async () => pending.resolve(json(401, { code: 'unauthenticated', message: 'x' })))

    expect(auth.expire).not.toHaveBeenCalled()
    expect(errors).not.toHaveBeenCalled()
  })

  it('runs toggles on two rows at the same time and applies each confirmation to its own row', async () => {
    const first = deferred()
    const second = deferred()
    const fetchMock = stubFetch({
      [LIST]: {
        status: 200,
        body: {
          items: [participantAccount(), participantAccount({ id: 'user-2', email: 'second@example.com', active: false })],
        },
      },
      [PATCH]: () => first.promise,
      'PATCH /v1/admin/participants/user-2': () => second.promise,
    })
    renderWithAuth(<AdminParticipantsPage />, adminUser())
    const rowOne = (await screen.findByText('person@example.com')).closest('tr')!
    const rowTwo = screen.getByText('second@example.com').closest('tr')!
    fireEvent.click(within(rowOne).getByRole('button', { name: 'Отключить' }))
    fireEvent.click(within(rowTwo).getByRole('button', { name: 'Включить' }))
    expect(within(rowOne).getByRole('button', { name: 'Отключение…' })).toHaveAttribute('aria-disabled', 'true')
    expect(within(rowTwo).getByRole('button', { name: 'Включение…' })).toHaveAttribute('aria-disabled', 'true')

    await act(async () => second.resolve(new Response(null, { status: 204 })))
    expect(within(rowTwo).getByText('Активен')).toBeInTheDocument()
    expect(within(rowOne).getByText('Активен')).toBeInTheDocument()
    expect(within(rowOne).getByRole('button', { name: 'Отключение…' })).toBeInTheDocument()

    await act(async () => first.resolve(new Response(null, { status: 204 })))
    expect(within(rowOne).getByText('Отключён')).toBeInTheDocument()
    expect(within(rowTwo).getByText('Активен')).toBeInTheDocument()
    expect(JSON.parse(String(callsTo(fetchMock, 'PATCH', '/v1/admin/participants/user-2')[0][1]?.body))).toEqual({
      active: true,
    })
  })

  it('enables a disabled participant after confirmation', async () => {
    const pending = deferred()
    const fetchMock = stubFetch({
      [LIST]: { status: 200, body: { items: [participantAccount({ active: false })] } },
      [PATCH]: () => pending.promise,
    })
    renderWithAuth(<AdminParticipantsPage />, adminUser())
    fireEvent.click(await screen.findByRole('button', { name: 'Включить' }))
    expect(screen.getByRole('button', { name: 'Включение…' })).toHaveAttribute('aria-disabled', 'true')
    expect(screen.getByText('Отключён')).toBeInTheDocument()

    await act(async () => pending.resolve(new Response(null, { status: 204 })))
    expect(await screen.findByText('Активен')).toBeInTheDocument()
    const [, init] = callsTo(fetchMock, 'PATCH', PATCH_PATH)[0]
    expect(JSON.parse(String(init?.body))).toEqual({ active: true })
  })

  it('shows a generic error on a failed toggle, keeps the row and allows retry', async () => {
    const fetchMock = stubFetch({
      [LIST]: { status: 200, body: { items: [participantAccount({ active: true })] } },
      [PATCH]: [{ status: 500, body: { code: 'internal_error', message: 'pq: private detail' } }, { status: 204 }],
    })
    renderWithAuth(<AdminParticipantsPage />, adminUser())
    fireEvent.click(await screen.findByRole('button', { name: 'Отключить' }))

    expect(await screen.findByRole('alert')).toHaveTextContent('Не удалось изменить состояние участника. Повторите попытку.')
    expect(screen.queryByText(/private detail/)).not.toBeInTheDocument()
    expect(screen.getByText('Активен')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Отключить' }))
    expect(await screen.findByText('Отключён')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(callsTo(fetchMock, 'PATCH', PATCH_PATH)).toHaveLength(2)
  })

  it.each([
    [401, 'unauthenticated'],
    [403, 'account_disabled'],
  ])('expires the session when a toggle answers %s %s', async (status, code) => {
    stubFetch({
      [LIST]: { status: 200, body: { items: [participantAccount()] } },
      [PATCH]: { status, body: { code, message: 'private' } },
    })
    const { auth } = renderWithAuth(<AdminParticipantsPage />, adminUser())
    fireEvent.click(await screen.findByRole('button', { name: 'Отключить' }))
    await vi.waitFor(() => expect(auth.expire).toHaveBeenCalledTimes(1))
    expect(screen.getByText('Активен')).toBeInTheDocument()
  })

  it('opens the reset dialog for the row and restores focus to its trigger on close', async () => {
    stubFetch({ [LIST]: { status: 200, body: { items: [participantAccount()] } } })
    renderWithAuth(<AdminParticipantsPage />, adminUser())
    const user = userEvent.setup()
    const trigger = await screen.findByRole('button', { name: 'Сбросить пароль' })

    await user.click(trigger)
    const dialog = screen.getByRole('dialog', { name: 'Сброс пароля участника' })
    expect(dialog).toHaveTextContent('person@example.com')
    await user.click(within(dialog).getByRole('button', { name: 'Закрыть' }))

    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(trigger).toHaveFocus()
  })

  it('restores focus to the reset trigger even when the click did not focus it', async () => {
    stubFetch({ [LIST]: { status: 200, body: { items: [participantAccount()] } } })
    renderWithAuth(<AdminParticipantsPage />, adminUser())
    const trigger = await screen.findByRole('button', { name: 'Сбросить пароль' })
    // Safari and Firefox on macOS do not focus a button on click.
    fireEvent.click(trigger)
    expect(trigger).not.toHaveFocus()
    fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape' })
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(trigger).toHaveFocus()
  })

  it('removes a participant whose reset answers 404 and returns focus to the heading on close', async () => {
    stubFetch({
      [LIST]: {
        status: 200,
        body: { items: [participantAccount(), participantAccount({ id: 'user-2', email: 'second@example.com' })] },
      },
      'POST /v1/admin/participants/user-1/password-reset': { status: 404, body: { code: 'not_found', message: 'private' } },
    })
    renderWithAuth(<AdminParticipantsPage />, adminUser())
    const row = (await screen.findByText('person@example.com')).closest('tr')!
    fireEvent.click(within(row).getByRole('button', { name: 'Сбросить пароль' }))
    const dialog = screen.getByRole('dialog')
    fireEvent.change(within(dialog).getByLabelText('Временный пароль'), { target: { value: 'temporary-pass-12' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Сбросить пароль' }))

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'Участник больше не найден и убран из списка.',
    )
    expect(within(dialog).queryByRole('button', { name: 'Сбросить пароль' })).not.toBeInTheDocument()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Закрыть' }))

    expect(screen.queryByText('person@example.com')).not.toBeInTheDocument()
    expect(screen.getByText('second@example.com')).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Участники' })).toHaveFocus()
  })

  it('marks the row as requiring a password change after a confirmed reset', async () => {
    stubFetch({
      [LIST]: { status: 200, body: { items: [participantAccount()] } },
      'POST /v1/admin/participants/user-1/password-reset': { status: 200, body: { temporary_password: 'temporary-pass-12' } },
    })
    renderWithAuth(<AdminParticipantsPage />, adminUser())
    fireEvent.click(await screen.findByRole('button', { name: 'Сбросить пароль' }))
    const dialog = screen.getByRole('dialog')
    fireEvent.change(within(dialog).getByLabelText('Временный пароль'), { target: { value: 'temporary-pass-12' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Сбросить пароль' }))
    expect(await within(dialog).findByText('temporary-pass-12')).toBeInTheDocument()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Закрыть' }))

    expect(screen.queryByText('temporary-pass-12')).not.toBeInTheDocument()
    const row = screen.getByText('person@example.com').closest('tr')!
    expect(within(row).getByText('Требуется')).toBeInTheDocument()
  })
})

describe('/admin/participants route', () => {
  function renderApp(path = '/admin/participants') {
    const router = createMemoryRouter(routes, { initialEntries: [path] })
    render(<RouterProvider router={router} />)
    return router
  }

  it('mounts the page with the admin shell link for administrators', async () => {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 200, body: adminUser() },
      [LIST]: { status: 200, body: { items: [participantAccount()] } },
    })
    renderApp()
    expect(await screen.findByText('person@example.com')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Участники' })).toHaveAttribute('href', '/admin/participants')
    expect(callsTo(fetchMock, 'GET', LIST_PATH)).toHaveLength(1)
    expect(libraryCalls(fetchMock)).toHaveLength(0)
  })

  it.each(['editor', 'participant'])('denies %s users without issuing admin API calls', async (role) => {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 200, body: { ...adminUser(), id: 'user-9', role } },
      [LIST]: { status: 200, body: { items: [participantAccount()] } },
    })
    renderApp()
    expect(await screen.findByText('Нет доступа: требуется роль администратора.')).toBeInTheDocument()
    expect(screen.queryByText('person@example.com')).not.toBeInTheDocument()
    expect(fetchMock.mock.calls.filter(([url]) => String(url).startsWith('/v1/admin/'))).toHaveLength(0)
  })

  it('sends a temporary-password admin to the password change page first', async () => {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 200, body: { ...adminUser(), must_change_password: true } },
      [LIST]: { status: 200, body: { items: [participantAccount()] } },
    })
    renderApp()
    expect(await screen.findByRole('heading', { name: 'Смена пароля' })).toBeInTheDocument()
    expect(callsTo(fetchMock, 'GET', LIST_PATH)).toHaveLength(0)
  })

  it('redirects anonymous users to login without admin API calls', async () => {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
    })
    renderApp()
    expect(await screen.findByRole('heading', { name: 'Вход для персонала' })).toBeInTheDocument()
    expect(callsTo(fetchMock, 'GET', LIST_PATH)).toHaveLength(0)
  })

  it('returns to login when the list finds the session gone', async () => {
    stubFetch({
      'GET /v1/auth/me': { status: 200, body: adminUser() },
      [LIST]: { status: 401, body: { code: 'unauthenticated', message: 'x' } },
    })
    const router = renderApp()
    expect(await screen.findByRole('heading', { name: 'Вход для персонала' })).toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/login')
  })
})
