import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it } from 'vitest'
import { AppRoutes } from '../App'
import { AuthProvider } from './AuthProvider'
import { callsTo, stubFetch } from '../test/fetchRoutes'

const admin = { id: 'u1', email: 'admin@example.com', role: 'admin' }

function renderApp(path = '/login') {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <AuthProvider>
        <AppRoutes />
      </AuthProvider>
    </MemoryRouter>,
  )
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
})
