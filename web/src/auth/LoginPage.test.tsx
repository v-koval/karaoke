import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { describe, expect, it } from 'vitest'
import { routes } from '../App'
import { callsTo, stubFetch } from '../test/fetchRoutes'

const admin = { id: 'u1', email: 'admin@example.com', role: 'admin' }
const participant = { id: 'participant-1', email: 'person@example.com', role: 'participant', must_change_password: false }

const catalogRoutes = {
  'GET /v1/catalog?q=&language=&accompaniment_mode=&sort=newest&limit=24': {
    status: 200,
    body: { items: [], next_cursor: null },
  },
  'GET /v1/favorites': { status: 200, body: { items: [], next_cursor: null } },
  'GET /v1/history': { status: 200, body: { items: [], next_cursor: null } },
}

function renderApp(path: string | { pathname: string; state?: { from?: string } } = '/login') {
  return render(<RouterProvider router={createMemoryRouter(routes, { initialEntries: [path] })} />)
}

async function fillAndSubmit(email: string, password: string) {
  const user = userEvent.setup()
  await user.type(await screen.findByLabelText('Электронная почта'), email)
  await user.type(screen.getByLabelText('Пароль'), password)
  await user.click(screen.getByRole('button', { name: 'Войти' }))
}

describe('LoginPage', () => {
  it('redirects anonymous users to login', async () => {
    stubFetch({ 'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } } })
    renderApp('/productions')
    expect(await screen.findByRole('heading', { name: 'Вход для персонала' })).toBeInTheDocument()
  })

  it('logs in, stores the user from the response and navigates to productions', async () => {
    document.cookie = 'karaoke_csrf=stale; path=/'
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
      'POST /v1/auth/login': { status: 200, body: admin },
      'GET /v1/productions': { status: 200, body: { items: [] } },
    })
    renderApp('/login')
    await fillAndSubmit('admin@example.com', 's3cret-pass')

    expect(await screen.findByRole('heading', { name: 'Постановки' })).toBeInTheDocument()
    expect(screen.getByText('admin@example.com')).toBeInTheDocument()
    const [, init] = callsTo(fetchMock, 'POST', '/v1/auth/login')[0]
    expect(JSON.parse(String(init!.body))).toEqual({ email: 'admin@example.com', password: 's3cret-pass' })
    expect(new Headers(init!.headers).has('X-CSRF-Token')).toBe(false)
    expect(localStorage.length).toBe(0)
    expect(sessionStorage.length).toBe(0)
  })

  it('shows a generic Russian error for invalid credentials', async () => {
    stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
      'POST /v1/auth/login': { status: 401, body: { code: 'invalid_credentials', message: 'Invalid email or password' } },
    })
    renderApp('/login')
    await fillAndSubmit('admin@example.com', 'wrong')
    expect(await screen.findByRole('alert')).toHaveTextContent('Неверный адрес электронной почты или пароль.')
    expect(screen.queryByText(/Invalid email/)).not.toBeInTheDocument()
    expect(screen.getByLabelText('Пароль')).toHaveValue('')
  })

  it('never shows server error details', async () => {
    stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
      'POST /v1/auth/login': { status: 500, body: { code: 'internal_error', message: 'pq: connection refused at 10.0.0.5' } },
    })
    renderApp('/login')
    await fillAndSubmit('admin@example.com', 'whatever')
    expect(await screen.findByRole('alert')).toHaveTextContent('Не удалось войти. Повторите попытку позже.')
    expect(screen.queryByText(/10\.0\.0\.5/)).not.toBeInTheDocument()
  })

  it('logs out through the CSRF-protected endpoint', async () => {
    document.cookie = 'karaoke_csrf=csrf-123; path=/'
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 200, body: admin },
      'GET /v1/productions': { status: 200, body: { items: [] } },
      'POST /v1/auth/logout': () => new Response(null, { status: 204 }),
    })
    renderApp('/productions')
    await userEvent.setup().click(await screen.findByRole('button', { name: 'Выйти' }))

    expect(await screen.findByRole('heading', { name: 'Вход для персонала' })).toBeInTheDocument()
    const [, init] = callsTo(fetchMock, 'POST', '/v1/auth/logout')[0]
    expect(new Headers(init!.headers).get('X-CSRF-Token')).toBe('csrf-123')
  })

  it('refuses non-staff roles', async () => {
    stubFetch({ 'GET /v1/auth/me': { status: 200, body: { id: 'u2', email: 'v@example.com', role: 'viewer' } } })
    renderApp('/productions')
    expect(await screen.findByText('Нет доступа: требуется роль администратора или редактора.')).toBeInTheDocument()
  })

  it('logs a participant into the catalog with prefix identity and no staff navigation', async () => {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
      'POST /v1/auth/login': { status: 200, body: participant },
      ...catalogRoutes,
    })
    renderApp('/login')
    await fillAndSubmit(participant.email, 'participant-password')

    expect(await screen.findByRole('heading', { name: 'Каталог' })).toBeInTheDocument()
    expect(screen.getByText('person')).toBeInTheDocument()
    expect(screen.queryByText(participant.email)).not.toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Каталог' })).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Постановки' })).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Новая постановка' })).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Пакеты' })).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Участники' })).not.toBeInTheDocument()
    expect(callsTo(fetchMock, 'GET', '/v1/productions')).toHaveLength(0)
    expect(localStorage.length).toBe(0)
    expect(sessionStorage.length).toBe(0)
  })

  it('uses /catalog as the participant root default', async () => {
    stubFetch({ 'GET /v1/auth/me': { status: 200, body: participant }, ...catalogRoutes })
    renderApp('/')
    expect(await screen.findByRole('heading', { name: 'Каталог' })).toBeInTheDocument()
  })

  it.each(['/productions', '/admin/participants', '//evil.example', '/login'])(
    'replaces unsafe or staff-only participant redirect %s with the catalog',
    async (from) => {
      const fetchMock = stubFetch({
        'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
        'POST /v1/auth/login': { status: 200, body: participant },
        ...catalogRoutes,
      })
      renderApp({ pathname: '/login', state: { from } })
      await fillAndSubmit(participant.email, 'participant-password')
      expect(await screen.findByRole('heading', { name: 'Каталог' })).toBeInTheDocument()
      expect(callsTo(fetchMock, 'GET', '/v1/productions')).toHaveLength(0)
      expect(callsTo(fetchMock, 'GET', '/v1/admin/participants')).toHaveLength(0)
    },
  )

  it('does not redirect staff into an authentication route with a query string', async () => {
    stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
      'POST /v1/auth/login': { status: 200, body: admin },
      'GET /v1/productions': { status: 200, body: { items: [] } },
    })
    renderApp({ pathname: '/login', state: { from: '/register?next=/productions' } })
    await fillAndSubmit(admin.email, 'admin-password')
    expect(await screen.findByRole('heading', { name: 'Постановки' })).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Регистрация' })).not.toBeInTheDocument()
  })

  it('preserves a safe participant catalog redirect including its query', async () => {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
      'POST /v1/auth/login': { status: 200, body: participant },
      ...catalogRoutes,
      'GET /v1/catalog': { status: 200, body: { items: [], next_cursor: null } },
    })
    renderApp({ pathname: '/login', state: { from: '/catalog?q=folk&sort=title' } })
    await fillAndSubmit(participant.email, 'participant-password')
    expect(await screen.findByRole('heading', { name: 'Каталог' })).toBeInTheDocument()
    expect(screen.getByLabelText('Поиск')).toHaveValue('folk')
    expect(screen.getByLabelText('Сортировка')).toHaveValue('title')
    expect(
      fetchMock.mock.calls.some(([url]) =>
        String(url).includes('/v1/catalog?q=folk&language=&accompaniment_mode=&sort=title&limit=24'),
      ),
    ).toBe(true)
  })

  it.each([
    { role: 'editor', adminLink: false },
    { role: 'admin', adminLink: true },
  ])('shows catalog and role-appropriate shell links to $role', async ({ role, adminLink }) => {
    stubFetch({
      'GET /v1/auth/me': { status: 200, body: { ...admin, role } },
      ...catalogRoutes,
    })
    renderApp('/catalog')
    expect(await screen.findByRole('heading', { name: 'Каталог' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Каталог' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Постановки' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Новая постановка' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Пакеты' })).toBeInTheDocument()
    if (adminLink) expect(screen.getByRole('link', { name: 'Участники' })).toHaveAttribute('href', '/admin/participants')
    else expect(screen.queryByRole('link', { name: 'Участники' })).not.toBeInTheDocument()
  })

  it('mounts the participant player route for a signed-in participant', async () => {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 200, body: participant },
      ...catalogRoutes,
      'GET /v1/catalog/p1/player': { status: 404, body: { code: 'not_found', message: 'x' } },
      'POST /v1/history/p1': { status: 200, body: { production_id: 'p1', last_opened_at: '2026-12-03T10:00:00Z' } },
    })
    renderApp('/catalog/p1')
    expect(await screen.findByText(/Песня не найдена/)).toBeInTheDocument()
    expect(screen.queryByText('Страница не найдена.')).toBeNull()
    expect(callsTo(fetchMock, 'GET', '/v1/catalog/p1/player')).toHaveLength(1)
  })

  it.each([
    [true, true],
    [false, false],
  ])('shows the registration link only while registration is open (enabled=%s)', async (enabled, link) => {
    stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
      'GET /v1/auth/register/status': { status: 200, body: { enabled } },
    })
    renderApp('/login')
    await screen.findByRole('heading', { name: 'Вход для персонала' })
    if (link) {
      expect(await screen.findByRole('link', { name: 'Регистрация' })).toHaveAttribute('href', '/register')
    } else {
      expect(await screen.findByText('Нет аккаунта? Обратитесь к администратору.')).toBeInTheDocument()
      expect(screen.queryByRole('link', { name: 'Регистрация' })).not.toBeInTheDocument()
    }
  })

  it('keeps the registration link when the status request fails', async () => {
    stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
      'GET /v1/auth/register/status': { status: 500, body: { code: 'internal_error', message: 'x' } },
    })
    renderApp('/login')
    expect(await screen.findByRole('link', { name: 'Регистрация' })).toBeInTheDocument()
  })
})
