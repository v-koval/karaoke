import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createMemoryRouter, Outlet, RouterProvider } from 'react-router-dom'
import { describe, expect, it } from 'vitest'
import { routes } from '../App'
import { callsTo, json, stubFetch } from '../test/fetchRoutes'
import { AuthContext, AuthProvider, useAuth } from './AuthProvider'
import { PasswordChangePage } from './PasswordChangePage'
import { RequireAdmin, RequireUser } from './RequireUser'

const temporaryAdmin = {
  id: 'admin-1',
  email: 'admin@example.com',
  role: 'admin',
  must_change_password: true,
}

const activeAdmin = { ...temporaryAdmin, must_change_password: false }

function renderApp(path: string) {
  return render(<RouterProvider router={createMemoryRouter(routes, { initialEntries: [path] })} />)
}

async function fillPasswordForm(current = 'temporary-password', next = 'new-password-12') {
  const user = userEvent.setup()
  await user.type(await screen.findByLabelText('Текущий пароль'), current)
  await user.type(screen.getByLabelText('Новый пароль'), next)
  return user
}

describe('PasswordGate and PasswordChangePage', () => {
  it('redirects forced-password users without mounting protected children or calling their APIs', async () => {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 200, body: temporaryAdmin },
    })

    renderApp('/productions')

    expect(await screen.findByRole('heading', { name: 'Смена пароля' })).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Постановки' })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Выйти' })).toBeInTheDocument()
    expect(callsTo(fetchMock, 'GET', '/v1/auth/me')).toHaveLength(1)
    expect(callsTo(fetchMock, 'GET', '/v1/productions')).toHaveLength(0)
  })

  it('redirects temporary participants before the staff role check', async () => {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': {
        status: 200,
        body: { id: 'participant-1', email: 'person@example.com', role: 'participant', must_change_password: true },
      },
    })

    renderApp('/productions')

    expect(await screen.findByRole('heading', { name: 'Смена пароля' })).toBeInTheDocument()
    expect(screen.queryByText('Нет доступа: требуется роль администратора или редактора.')).not.toBeInTheDocument()
    expect(callsTo(fetchMock, 'GET', '/v1/productions')).toHaveLength(0)
  })

  it('returns a participant to catalog rather than a staff-only origin', async () => {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': {
        status: 200,
        body: { id: 'participant-1', email: 'person@example.com', role: 'participant', must_change_password: true },
      },
      'POST /v1/auth/password/change': {
        status: 200,
        body: { id: 'participant-1', email: 'person@example.com', role: 'participant', must_change_password: false },
      },
      'GET /v1/catalog?q=&language=&accompaniment_mode=&sort=newest&limit=24': {
        status: 200,
        body: { items: [], next_cursor: null },
      },
      'GET /v1/favorites': { status: 200, body: { items: [], next_cursor: null } },
      'GET /v1/history': { status: 200, body: { items: [], next_cursor: null } },
    })
    const router = createMemoryRouter(routes, { initialEntries: ['/productions'] })
    render(<RouterProvider router={router} />)
    const user = await fillPasswordForm()

    await user.click(screen.getByRole('button', { name: 'Сменить пароль' }))

    expect(await screen.findByRole('heading', { name: 'Каталог' })).toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/catalog')
    expect(screen.queryByText('Нет доступа: требуется роль администратора или редактора.')).not.toBeInTheDocument()
    expect(callsTo(fetchMock, 'GET', '/v1/productions')).toHaveLength(0)
  })

  it('validates 12–128 character new passwords before calling the API', async () => {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 200, body: temporaryAdmin },
    })
    renderApp('/account/password')
    const user = await fillPasswordForm('temporary-password', 'short')

    await user.click(screen.getByRole('button', { name: 'Сменить пароль' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Новый пароль должен содержать от 12 до 128 символов.',
    )
    expect(callsTo(fetchMock, 'POST', '/v1/auth/password/change')).toHaveLength(0)
  })

  it('accepts 128 Unicode characters at the upper password boundary', async () => {
    stubFetch({
      'GET /v1/auth/me': { status: 200, body: temporaryAdmin },
      'POST /v1/auth/password/change': { status: 200, body: activeAdmin },
      'GET /v1/productions': { status: 200, body: { items: [] } },
    })
    renderApp('/productions')
    const password = '🔐'.repeat(128)
    const user = await fillPasswordForm('temporary-password', password)

    expect(screen.getByLabelText('Новый пароль')).toHaveValue(password)
    await user.click(screen.getByRole('button', { name: 'Сменить пароль' }))
    expect(await screen.findByRole('heading', { name: 'Постановки' })).toBeInTheDocument()
  })

  it('changes the password, uses the safe returned user, and opens the original staff page', async () => {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 200, body: temporaryAdmin },
      'POST /v1/auth/password/change': { status: 200, body: activeAdmin },
      'GET /v1/productions': { status: 200, body: { items: [] } },
    })
    document.cookie = 'karaoke_csrf=csrf-password; path=/'
    renderApp('/productions')
    const user = await fillPasswordForm()

    await user.click(screen.getByRole('button', { name: 'Сменить пароль' }))

    expect(await screen.findByRole('heading', { name: 'Постановки' })).toBeInTheDocument()
    const request = callsTo(fetchMock, 'POST', '/v1/auth/password/change')[0][1]!
    expect(JSON.parse(String(request.body))).toEqual({
      current_password: 'temporary-password',
      new_password: 'new-password-12',
    })
    expect(new Headers(request.headers).get('X-CSRF-Token')).toBe('csrf-password')
    expect(callsTo(fetchMock, 'GET', '/v1/productions')).toHaveLength(1)
  })

  it('revokes a late rotation session after an explicit logout and stays anonymous', async () => {
    function LogoutProbe() {
      const { state, logout } = useAuth()
      return (
        <>
          <p>{state.status}</p>
          <button type="button" onClick={() => void logout()}>
            Logout probe
          </button>
        </>
      )
    }

    let resolveChange!: (response: Response) => void
    const change = new Promise<Response>((resolve) => {
      resolveChange = resolve
    })
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 200, body: temporaryAdmin },
      'POST /v1/auth/password/change': () => change,
      'POST /v1/auth/logout': () => new Response(null, { status: 204 }),
    })
    const router = createMemoryRouter(
      [
        {
          path: '/account/password',
          element: (
            <AuthProvider>
              <PasswordChangePage />
              <LogoutProbe />
            </AuthProvider>
          ),
        },
        { path: '/productions', element: <p>Unexpected staff destination</p> },
      ],
      { initialEntries: ['/account/password'] },
    )
    render(<RouterProvider router={router} />)
    const user = await fillPasswordForm()
    await user.click(screen.getByRole('button', { name: 'Сменить пароль' }))
    await user.click(screen.getByRole('button', { name: 'Logout probe' }))
    expect(await screen.findByText('anonymous')).toBeInTheDocument()
    expect(callsTo(fetchMock, 'POST', '/v1/auth/logout')).toHaveLength(1)

    await act(async () => {
      resolveChange(json(200, activeAdmin))
      await new Promise((resolve) => setTimeout(resolve, 0))
    })

    await waitFor(() => expect(callsTo(fetchMock, 'POST', '/v1/auth/logout')).toHaveLength(2))
    expect(screen.getByText('anonymous')).toBeInTheDocument()
    expect(screen.queryByText('Unexpected staff destination')).not.toBeInTheDocument()
    expect(router.state.location.pathname).toBe('/account/password')
  })

  it('suppresses password-change navigation after the page unmounts', async () => {
    let resolveChange!: (response: Response) => void
    const change = new Promise<Response>((resolve) => {
      resolveChange = resolve
    })
    stubFetch({
      'GET /v1/auth/me': { status: 200, body: temporaryAdmin },
      'POST /v1/auth/password/change': () => change,
    })
    const router = createMemoryRouter(routes, { initialEntries: ['/account/password'] })
    render(<RouterProvider router={router} />)
    const user = await fillPasswordForm()
    await user.click(screen.getByRole('button', { name: 'Сменить пароль' }))

    await act(async () => {
      await router.navigate('/elsewhere')
    })
    expect(router.state.location.pathname).toBe('/elsewhere')

    await act(async () => {
      resolveChange(json(200, activeAdmin))
      await new Promise((resolve) => setTimeout(resolve, 0))
    })

    expect(router.state.location.pathname).toBe('/elsewhere')
  })

  it('expires a revoked session instead of treating it as a wrong current password', async () => {
    stubFetch({
      'GET /v1/auth/me': { status: 200, body: temporaryAdmin },
      'POST /v1/auth/password/change': { status: 401, body: { code: 'unauthenticated', message: 'session revoked' } },
    })
    renderApp('/account/password')
    const user = await fillPasswordForm()

    await user.click(screen.getByRole('button', { name: 'Сменить пароль' }))

    expect(await screen.findByRole('heading', { name: 'Вход для персонала' })).toBeInTheDocument()
    expect(screen.queryByText(/session revoked/)).not.toBeInTheDocument()
  })

  it('keeps an invalid-current-password response on the change form', async () => {
    stubFetch({
      'GET /v1/auth/me': { status: 200, body: temporaryAdmin },
      'POST /v1/auth/password/change': { status: 401, body: { code: 'invalid_credentials', message: 'wrong password' } },
    })
    renderApp('/account/password')
    const user = await fillPasswordForm()

    await user.click(screen.getByRole('button', { name: 'Сменить пароль' }))

    expect(await screen.findByRole('alert')).toHaveTextContent('Текущий пароль неверен. Повторите попытку.')
    expect(screen.getByRole('heading', { name: 'Смена пароля' })).toBeInTheDocument()
  })

  it('leaves logout available while a password change is required', async () => {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 200, body: temporaryAdmin },
      'POST /v1/auth/logout': () => new Response(null, { status: 204 }),
    })
    renderApp('/account/password')

    await userEvent.setup().click(await screen.findByRole('button', { name: 'Выйти' }))

    expect(await screen.findByRole('heading', { name: 'Вход для персонала' })).toBeInTheDocument()
    expect(callsTo(fetchMock, 'POST', '/v1/auth/logout')).toHaveLength(1)
  })

  it('treats an account-disabled me response as anonymous', async () => {
    stubFetch({
      'GET /v1/auth/me': { status: 403, body: { code: 'account_disabled', message: 'private account state' } },
    })

    renderApp('/account/password')

    expect(await screen.findByRole('heading', { name: 'Вход для персонала' })).toBeInTheDocument()
    expect(screen.queryByText(/private account state/)).not.toBeInTheDocument()
  })

  it('shows RequireUser errors and retries the me probe', async () => {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': [
        { status: 500, body: { code: 'internal_error', message: 'private database error' } },
        { status: 200, body: activeAdmin },
      ],
    })
    renderApp('/account/password')

    expect(await screen.findByRole('alert')).toHaveTextContent('Не удалось проверить вход. Сервер недоступен.')
    await userEvent.setup().click(screen.getByRole('button', { name: 'Повторить' }))

    expect(await screen.findByRole('heading', { name: 'Смена пароля' })).toBeInTheDocument()
    expect(callsTo(fetchMock, 'GET', '/v1/auth/me')).toHaveLength(2)
  })

  it('redirects anonymous RequireUser routes to login', async () => {
    stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
    })

    renderApp('/account/password')

    expect(await screen.findByRole('heading', { name: 'Вход для персонала' })).toBeInTheDocument()
  })

  it('exports the existing AuthContext for typed auth fixtures', () => {
    expect(AuthContext).toBeDefined()
  })
})

describe('AuthProvider initial probe ordering', () => {
  it('does not let a late me response overwrite a newer login', async () => {
    let resolveMe!: (response: Response) => void
    const me = new Promise<Response>((resolve) => {
      resolveMe = resolve
    })
    stubFetch({
      'GET /v1/auth/me': () => me,
      'POST /v1/auth/login': { status: 200, body: activeAdmin },
      'GET /v1/productions': { status: 200, body: { items: [] } },
    })
    renderApp('/login')
    const user = userEvent.setup()
    await user.type(await screen.findByLabelText('Электронная почта'), 'admin@example.com')
    await user.type(screen.getByLabelText('Пароль'), 'temporary-password')
    await user.click(screen.getByRole('button', { name: 'Войти' }))
    expect(await screen.findByRole('heading', { name: 'Постановки' })).toBeInTheDocument()

    await act(async () => {
      resolveMe(json(401, { code: 'unauthenticated', message: 'stale anonymous probe' }))
      await new Promise((resolve) => setTimeout(resolve, 0))
    })

    expect(screen.getByRole('heading', { name: 'Постановки' })).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Вход для персонала' })).not.toBeInTheDocument()
  })

  it('does not let a late me response overwrite a newer registration', async () => {
    function RegisterProbe() {
      const { state, register } = useAuth()
      return (
        <>
          <p>{state.status === 'authenticated' ? `authenticated:${state.user.role}` : state.status}</p>
          <button
            type="button"
            onClick={() =>
              void register({
                email: 'person@example.com',
                password: 'password-12345',
                challenge_id: 'challenge-1',
                challenge: '00'.repeat(16),
                nonce: '1',
              })
            }
          >
            Register probe
          </button>
        </>
      )
    }

    let resolveMe!: (response: Response) => void
    const me = new Promise<Response>((resolve) => {
      resolveMe = resolve
    })
    stubFetch({
      'GET /v1/auth/me': () => me,
      'POST /v1/auth/register': {
        status: 201,
        body: { id: 'participant-1', email: 'person@example.com', role: 'participant', must_change_password: false },
      },
    })
    render(
      <AuthProvider>
        <RegisterProbe />
      </AuthProvider>,
    )
    await userEvent.setup().click(await screen.findByRole('button', { name: 'Register probe' }))
    expect(await screen.findByText('authenticated:participant')).toBeInTheDocument()

    await act(async () => {
      resolveMe(json(401, { code: 'unauthenticated', message: 'stale anonymous probe' }))
      await new Promise((resolve) => setTimeout(resolve, 0))
    })

    expect(screen.getByText('authenticated:participant')).toBeInTheDocument()
  })
})

describe('AuthProvider rotation barrier', () => {
  function deferredResponse() {
    let resolve!: (response: Response) => void
    const promise = new Promise<Response>((resolver) => {
      resolve = resolver
    })
    return { promise, resolve }
  }

  function TransitionProbe() {
    const { state, login, register, logout } = useAuth()
    return (
      <>
        <p>{state.status === 'authenticated' ? `user:${state.user.email}` : state.status}</p>
        <button type="button" onClick={() => void logout()}>
          Logout probe
        </button>
        <button type="button" onClick={() => void login('fresh@example.com', 'fresh-password-12')}>
          Login probe
        </button>
        <button
          type="button"
          onClick={() =>
            void register({
              email: 'fresh@example.com',
              password: 'fresh-password-12',
              challenge_id: 'challenge-1',
              challenge: '00'.repeat(16),
              nonce: '1',
            })
          }
        >
          Register probe
        </button>
      </>
    )
  }

  function renderTransitionProbe() {
    const router = createMemoryRouter(
      [
        {
          path: '/account/password',
          element: (
            <AuthProvider>
              <PasswordChangePage />
              <TransitionProbe />
            </AuthProvider>
          ),
        },
        { path: '/productions', element: <p>Unexpected staff destination</p> },
      ],
      { initialEntries: ['/account/password'] },
    )
    render(<RouterProvider router={router} />)
  }

  it('releases a pending fresh login only after late rotation cleanup finishes', async () => {
    const change = deferredResponse()
    const login = deferredResponse()
    const events: string[] = []
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 200, body: temporaryAdmin },
      'POST /v1/auth/password/change': async () => {
        events.push('change:start')
        const response = await change.promise
        events.push('change:end')
        return response
      },
      'POST /v1/auth/logout': async () => {
        events.push('logout:start')
        await Promise.resolve()
        events.push('logout:end')
        return new Response(null, { status: 204 })
      },
      'POST /v1/auth/login': async () => {
        events.push('login:start')
        const response = await login.promise
        events.push('login:end')
        return response
      },
    })
    renderTransitionProbe()
    const user = await fillPasswordForm()
    await user.click(screen.getByRole('button', { name: 'Сменить пароль' }))
    await user.click(screen.getByRole('button', { name: 'Logout probe' }))
    await user.click(screen.getByRole('button', { name: 'Login probe' }))
    expect(events).toEqual(['change:start', 'logout:start', 'logout:end'])

    await act(async () => {
      change.resolve(json(200, activeAdmin))
      await Promise.resolve()
    })
    await waitFor(() => expect(events).toContain('login:start'))

    expect(events).toEqual([
      'change:start',
      'logout:start',
      'logout:end',
      'change:end',
      'logout:start',
      'logout:end',
      'login:start',
    ])
    expect(callsTo(fetchMock, 'POST', '/v1/auth/logout')).toHaveLength(2)
    await act(async () => {
      login.resolve(json(200, { ...activeAdmin, email: 'fresh@example.com' }))
      await Promise.resolve()
    })
    expect(await screen.findByText('user:fresh@example.com')).toBeInTheDocument()
  })

  it.each(['login', 'register'] as const)('%s waits when compensating cleanup is already in flight', async (action) => {
    const change = deferredResponse()
    const cleanup = deferredResponse()
    const freshAuth = deferredResponse()
    const events: string[] = []
    let logoutCalls = 0
    const authPath = action === 'login' ? '/v1/auth/login' : '/v1/auth/register'
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 200, body: temporaryAdmin },
      'POST /v1/auth/password/change': async () => {
        events.push('change:start')
        const response = await change.promise
        events.push('change:end')
        return response
      },
      'POST /v1/auth/logout': async () => {
        logoutCalls += 1
        events.push('logout:start')
        if (logoutCalls > 1) await cleanup.promise
        events.push('logout:end')
        return new Response(null, { status: 204 })
      },
      [`POST ${authPath}`]: async () => {
        events.push(`${action}:start`)
        const response = await freshAuth.promise
        events.push(`${action}:end`)
        return response
      },
    })
    renderTransitionProbe()
    const user = await fillPasswordForm()
    await user.click(screen.getByRole('button', { name: 'Сменить пароль' }))
    await user.click(screen.getByRole('button', { name: 'Logout probe' }))
    await act(async () => {
      change.resolve(json(200, activeAdmin))
      await Promise.resolve()
    })
    await waitFor(() => expect(events).toEqual(['change:start', 'logout:start', 'logout:end', 'change:end', 'logout:start']))

    await user.click(screen.getByRole('button', { name: action === 'login' ? 'Login probe' : 'Register probe' }))
    expect(events).not.toContain(`${action}:start`)

    await act(async () => {
      cleanup.resolve(new Response(null, { status: 204 }))
      await Promise.resolve()
    })
    await waitFor(() => expect(events).toContain(`${action}:start`))
    expect(events.indexOf('logout:end', 4)).toBeLessThan(events.indexOf(`${action}:start`))
    expect(callsTo(fetchMock, 'POST', '/v1/auth/logout')).toHaveLength(2)

    await act(async () => {
      freshAuth.resolve(
        json(200, {
          id: 'fresh-user',
          email: 'fresh@example.com',
          role: action === 'login' ? 'admin' : 'participant',
          must_change_password: false,
        }),
      )
      await Promise.resolve()
    })
    expect(await screen.findByText('user:fresh@example.com')).toBeInTheDocument()
    expect(events.at(-1)).toBe(`${action}:end`)
  })
})

describe('RequireAdmin', () => {
  function renderAdmin(role: string) {
    stubFetch({
      'GET /v1/auth/me': {
        status: 200,
        body: { id: 'user-1', email: 'user@example.com', role, must_change_password: false },
      },
    })
    const router = createMemoryRouter(
      [
        {
          element: (
            <AuthProvider>
              <Outlet />
            </AuthProvider>
          ),
          children: [
            {
              path: '/admin',
              element: (
                <RequireUser>
                  <RequireAdmin>
                    <p>Admin only content</p>
                  </RequireAdmin>
                </RequireUser>
              ),
            },
          ],
        },
      ],
      { initialEntries: ['/admin'] },
    )
    render(<RouterProvider router={router} />)
  }

  it('permits admins', async () => {
    renderAdmin('admin')
    expect(await screen.findByText('Admin only content')).toBeInTheDocument()
  })

  it.each(['editor', 'participant'])('denies %s users', async (role) => {
    renderAdmin(role)
    expect(await screen.findByRole('alert')).toHaveTextContent('Нет доступа: требуется роль администратора.')
    expect(screen.queryByText('Admin only content')).not.toBeInTheDocument()
  })
})
