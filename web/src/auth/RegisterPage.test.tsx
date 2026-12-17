import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Outlet } from 'react-router-dom'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { callsTo, stubFetch } from '../test/fetchRoutes'
import { routes } from '../App'
import { FakeWorker } from '../test/fakeWorker'
import { AuthProvider } from './AuthProvider'
import { RegisterPage } from './RegisterPage'

const participant = {
  id: 'user-1',
  email: 'person@example.com',
  role: 'participant',
  must_change_password: false,
}

function challenge(id: string) {
  return {
    challenge_id: id,
    challenge: id === 'challenge-1' ? '00'.repeat(16) : '11'.repeat(16),
    difficulty: 18,
    expires_at: '2026-12-07T12:00:00Z',
  }
}

function renderRegister() {
  const router = createMemoryRouter(
    [
      {
        element: (
          <AuthProvider>
            <Outlet />
          </AuthProvider>
        ),
        children: [
          { path: '/register', element: <RegisterPage /> },
          { path: '/catalog', element: <h1>Каталог</h1> },
        ],
      },
    ],
    { initialEntries: ['/register'] },
  )
  return render(<RouterProvider router={router} />)
}

async function fillForm(email = 'person@example.com', password = 'password-12345') {
  const user = userEvent.setup()
  await user.type(await screen.findByLabelText('Электронная почта'), email)
  await user.type(screen.getByLabelText('Пароль'), password)
  return user
}

function solveLatest(nonce = '12345') {
  const worker = FakeWorker.instances.at(-1)!
  const message = worker.messages[0] as { id: string }
  act(() => worker.emit({ type: 'result', id: message.id, nonce }))
}

describe('RegisterPage', () => {
  let storageWrite: ReturnType<typeof vi.spyOn>

  beforeEach(() => {
    FakeWorker.reset()
    vi.stubGlobal('Worker', FakeWorker)
    localStorage.clear()
    sessionStorage.clear()
    storageWrite = vi.spyOn(Storage.prototype, 'setItem')
  })

  afterEach(() => {
    vi.useRealTimers()
    expect(storageWrite).not.toHaveBeenCalled()
    expect(localStorage.length).toBe(0)
    expect(sessionStorage.length).toBe(0)
  })

  it('registers with email/password, a fresh worker proof, and no browser storage', async () => {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
      'POST /v1/auth/register/challenge': { status: 200, body: challenge('challenge-1') },
      'POST /v1/auth/register': { status: 200, body: participant },
    })
    const { container } = renderRegister()
    const user = await fillForm()
    expect(container.querySelectorAll('input')).toHaveLength(2)

    await user.click(screen.getByRole('button', { name: 'Зарегистрироваться' }))
    await waitFor(() => expect(FakeWorker.instances).toHaveLength(1))
    expect(screen.getByRole('status')).toHaveTextContent('Вычисление подтверждения')
    expect(screen.getByRole('button', { name: 'Регистрация…' })).toBeDisabled()
    solveLatest()

    expect(await screen.findByRole('heading', { name: 'Каталог' })).toBeInTheDocument()
    const registration = callsTo(fetchMock, 'POST', '/v1/auth/register')[0][1]!
    expect(JSON.parse(String(registration.body))).toEqual({
      email: 'person@example.com',
      password: 'password-12345',
      challenge_id: 'challenge-1',
      challenge: '00'.repeat(16),
      nonce: '12345',
    })
    expect(new Headers(registration.headers).has('X-CSRF-Token')).toBe(false)
    const challengeRequest = callsTo(fetchMock, 'POST', '/v1/auth/register/challenge')[0][1]!
    expect(new Headers(challengeRequest.headers).has('X-CSRF-Token')).toBe(false)
  })

  it('shows field errors without issuing a challenge', async () => {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
    })
    renderRegister()
    const user = await fillForm('person@example.com', 'short')

    await user.click(screen.getByRole('button', { name: 'Зарегистрироваться' }))

    expect(await screen.findByText('Пароль должен содержать от 12 до 128 символов.')).toBeInTheDocument()
    expect(callsTo(fetchMock, 'POST', '/v1/auth/register/challenge')).toHaveLength(0)
  })

  it('accepts 128 Unicode characters at the registration password boundary', async () => {
    stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
      'POST /v1/auth/register/challenge': { status: 200, body: challenge('challenge-1') },
      'POST /v1/auth/register': { status: 200, body: participant },
    })
    renderRegister()
    const password = '🔐'.repeat(128)
    const user = await fillForm('person@example.com', password)

    expect(screen.getByLabelText('Пароль')).toHaveValue(password)
    await user.click(screen.getByRole('button', { name: 'Зарегистрироваться' }))
    await waitFor(() => expect(FakeWorker.instances).toHaveLength(1))
    solveLatest()
    expect(await screen.findByRole('heading', { name: 'Каталог' })).toBeInTheDocument()
  })

  it.each([
    {
      code: 'invalid_email',
      email: 'a@',
      expected: 'Введите корректный адрес электронной почты.',
    },
    {
      code: 'invalid_password',
      email: 'person@example.com',
      expected: 'Пароль должен содержать от 12 до 128 символов.',
    },
  ])('maps server $code validation to a Russian field error', async ({ code, email, expected }) => {
    stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
      'POST /v1/auth/register/challenge': { status: 200, body: challenge('challenge-1') },
      'POST /v1/auth/register': { status: 422, body: { code, message: 'private validation detail' } },
    })
    renderRegister()
    const user = await fillForm(email)
    await user.click(screen.getByRole('button', { name: 'Зарегистрироваться' }))
    await waitFor(() => expect(FakeWorker.instances).toHaveLength(1))
    solveLatest()

    expect(await screen.findByText(expected)).toBeInTheDocument()
    expect(screen.queryByText(/private validation detail/)).not.toBeInTheDocument()
  })

  it('uses a generic duplicate-account error and a fresh challenge on the next attempt', async () => {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
      'POST /v1/auth/register/challenge': [
        { status: 200, body: challenge('challenge-1') },
        { status: 200, body: challenge('challenge-2') },
      ],
      'POST /v1/auth/register': {
        status: 409,
        body: { code: 'registration_unavailable', message: 'account already exists at private@example.com' },
      },
    })
    renderRegister()
    const user = await fillForm()
    await user.click(screen.getByRole('button', { name: 'Зарегистрироваться' }))
    await waitFor(() => expect(FakeWorker.instances).toHaveLength(1))
    solveLatest()

    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('Не удалось зарегистрироваться. Повторите попытку.')
    expect(alert).not.toHaveTextContent('already exists')
    expect(alert).not.toHaveTextContent('private@example.com')

    await user.click(screen.getByRole('button', { name: 'Повторить' }))
    await waitFor(() => expect(FakeWorker.instances).toHaveLength(2))
    expect(callsTo(fetchMock, 'POST', '/v1/auth/register/challenge')).toHaveLength(2)
    const firstProof = FakeWorker.instances[0].messages[0] as { challenge: string }
    const secondProof = FakeWorker.instances[1].messages[0] as { challenge: string }
    expect(secondProof.challenge).not.toBe(firstProof.challenge)
  })

  it('obtains a fresh challenge after invalid, expired, or consumed proof', async () => {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
      'POST /v1/auth/register/challenge': [
        { status: 200, body: challenge('challenge-1') },
        { status: 200, body: challenge('challenge-2') },
      ],
      'POST /v1/auth/register': {
        status: 400,
        body: { code: 'invalid_challenge', message: 'consumed or expired challenge' },
      },
    })
    renderRegister()
    const user = await fillForm()
    await user.click(screen.getByRole('button', { name: 'Зарегистрироваться' }))
    await waitFor(() => expect(FakeWorker.instances).toHaveLength(1))
    solveLatest()

    expect(await screen.findByRole('alert')).toHaveTextContent('Проверка устарела. Повторите попытку.')
    await user.click(screen.getByRole('button', { name: 'Повторить' }))
    await waitFor(() => expect(FakeWorker.instances).toHaveLength(2))
    expect(callsTo(fetchMock, 'POST', '/v1/auth/register/challenge')).toHaveLength(2)
  })

  it('counts down from Retry-After before allowing another fresh attempt', async () => {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
      'POST /v1/auth/register/challenge': [
        { status: 200, body: challenge('challenge-1') },
        { status: 200, body: challenge('challenge-2') },
      ],
      'POST /v1/auth/register': () =>
        new Response(JSON.stringify({ code: 'rate_limited', message: 'private limiter detail' }), {
          status: 429,
          headers: { 'Content-Type': 'application/json', 'Retry-After': '1' },
        }),
    })
    renderRegister()
    const user = await fillForm()
    await user.click(screen.getByRole('button', { name: 'Зарегистрироваться' }))
    await waitFor(() => expect(FakeWorker.instances).toHaveLength(1))
    solveLatest()

    expect(await screen.findByRole('alert')).toHaveTextContent('Повторите через 1 с.')
    expect(screen.getByRole('button', { name: 'Повторить позже' })).toBeDisabled()
    expect(screen.queryByText(/private limiter detail/)).not.toBeInTheDocument()

    await waitFor(() => expect(screen.getByRole('button', { name: 'Повторить' })).toBeEnabled(), { timeout: 2500 })
    await user.click(screen.getByRole('button', { name: 'Повторить' }))
    await waitFor(() => expect(FakeWorker.instances).toHaveLength(2))
    expect(callsTo(fetchMock, 'POST', '/v1/auth/register/challenge')).toHaveLength(2)
  })

  it('expires the cooldown from the wall clock on visibility updates', async () => {
    stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
      'POST /v1/auth/register/challenge': { status: 200, body: challenge('challenge-1') },
      'POST /v1/auth/register': () =>
        new Response(JSON.stringify({ code: 'rate_limited', message: 'private limiter detail' }), {
          status: 429,
          headers: { 'Content-Type': 'application/json', 'Retry-After': '30' },
        }),
    })
    renderRegister()
    const user = await fillForm()
    await user.click(screen.getByRole('button', { name: 'Зарегистрироваться' }))
    await waitFor(() => expect(FakeWorker.instances).toHaveLength(1))
    solveLatest()
    expect(await screen.findByRole('alert')).toHaveTextContent('Повторите через 30 с.')
    expect(screen.getByRole('button', { name: 'Повторить позже' })).toBeDisabled()

    const now = Date.now()
    vi.useFakeTimers()
    act(() => {
      vi.setSystemTime(now + 31_000)
      document.dispatchEvent(new Event('visibilitychange'))
    })

    expect(screen.getByRole('button', { name: 'Повторить' })).toBeEnabled()
    vi.useRealTimers()
  })

  it('offers retry when Worker is unavailable and does not register without proof', async () => {
    vi.stubGlobal('Worker', undefined)
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
      'POST /v1/auth/register/challenge': [
        { status: 200, body: challenge('challenge-1') },
        { status: 200, body: challenge('challenge-2') },
      ],
      'POST /v1/auth/register': { status: 200, body: participant },
    })
    renderRegister()
    const user = await fillForm()
    await user.click(screen.getByRole('button', { name: 'Зарегистрироваться' }))

    expect(await screen.findByRole('alert')).toHaveTextContent('Фоновые вычисления недоступны. Повторите попытку.')
    expect(screen.getByRole('button', { name: 'Повторить' })).toBeEnabled()
    expect(callsTo(fetchMock, 'POST', '/v1/auth/register')).toHaveLength(0)

    vi.stubGlobal('Worker', FakeWorker)
    await user.click(screen.getByRole('button', { name: 'Повторить' }))
    await waitFor(() => expect(FakeWorker.instances).toHaveLength(1))
    expect(callsTo(fetchMock, 'POST', '/v1/auth/register/challenge')).toHaveLength(2)
  })

  it('cancels and terminates the worker on unmount', async () => {
    stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
      'POST /v1/auth/register/challenge': { status: 200, body: challenge('challenge-1') },
    })
    const view = renderRegister()
    const user = await fillForm()
    await user.click(screen.getByRole('button', { name: 'Зарегистрироваться' }))
    await waitFor(() => expect(FakeWorker.instances).toHaveLength(1))

    view.unmount()

    expect(FakeWorker.instances[0].terminated).toBe(true)
  })

  it('does not expose a network or server failure as account information', async () => {
    stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
      'POST /v1/auth/register/challenge': () => Promise.reject(new TypeError('offline at private host')),
    })
    renderRegister()
    const user = await fillForm()
    await user.click(screen.getByRole('button', { name: 'Зарегистрироваться' }))

    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('Не удалось зарегистрироваться. Повторите попытку.')
    expect(alert).not.toHaveTextContent('private host')
    expect(FakeWorker.instances).toHaveLength(0)
  })

  it('mounts the app registration route and navigates a new participant to the real catalog', async () => {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
      'POST /v1/auth/register/challenge': { status: 200, body: challenge('challenge-1') },
      'POST /v1/auth/register': { status: 200, body: participant },
      'GET /v1/catalog?q=&language=&accompaniment_mode=&sort=newest&limit=24': {
        status: 200,
        body: { items: [], next_cursor: null },
      },
      'GET /v1/favorites': { status: 200, body: { items: [], next_cursor: null } },
      'GET /v1/history': { status: 200, body: { items: [], next_cursor: null } },
    })
    render(<RouterProvider router={createMemoryRouter(routes, { initialEntries: ['/register'] })} />)
    const user = await fillForm()
    await user.click(screen.getByRole('button', { name: 'Зарегистрироваться' }))
    await waitFor(() => expect(FakeWorker.instances).toHaveLength(1))
    solveLatest()

    expect(await screen.findByRole('heading', { name: 'Каталог' })).toBeInTheDocument()
    expect(screen.getByText('person')).toBeInTheDocument()
    expect(callsTo(fetchMock, 'GET', '/v1/productions')).toHaveLength(0)
  })
  it.each([
    ['participant', participant, 'Каталог'],
    ['staff', { ...participant, id: 'user-2', email: 'editor@example.com', role: 'editor' }, 'Постановки'],
  ])('redirects an already signed-in %s to their default route', async (_name, me, heading) => {
    const fetchMock = stubFetch({ 'GET /v1/auth/me': { status: 200, body: me } })
    const router = createMemoryRouter(
      [
        {
          element: (
            <AuthProvider>
              <Outlet />
            </AuthProvider>
          ),
          children: [
            { path: '/register', element: <RegisterPage /> },
            { path: '/catalog', element: <h1>Каталог</h1> },
            { path: '/productions', element: <h1>Постановки</h1> },
          ],
        },
      ],
      { initialEntries: ['/register'] },
    )
    render(<RouterProvider router={router} />)

    expect(await screen.findByRole('heading', { name: heading })).toBeInTheDocument()
    expect(router.state.location.pathname).toBe(heading === 'Каталог' ? '/catalog' : '/productions')
    expect(screen.queryByRole('heading', { name: 'Регистрация' })).not.toBeInTheDocument()
    expect(callsTo(fetchMock, 'POST', '/v1/auth/register/challenge')).toHaveLength(0)
  })

  it('shows that registration is closed instead of the form', async () => {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
      'GET /v1/auth/register/status': { status: 200, body: { enabled: false } },
    })
    renderRegister()
    expect(await screen.findByText(/Самостоятельная регистрация закрыта/)).toBeInTheDocument()
    expect(screen.queryByLabelText('Электронная почта')).not.toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Войти' })).toHaveAttribute('href', '/login')
    expect(callsTo(fetchMock, 'POST', '/v1/auth/register/challenge')).toHaveLength(0)
  })

  it('switches to the closed message when the server refuses a challenge', async () => {
    stubFetch({
      'GET /v1/auth/me': { status: 401, body: { code: 'unauthenticated', message: 'x' } },
      'GET /v1/auth/register/status': { status: 200, body: { enabled: true } },
      'POST /v1/auth/register/challenge': {
        status: 403,
        body: { code: 'registration_disabled', message: 'Self-registration is disabled' },
      },
    })
    renderRegister()
    const user = await fillForm()
    await user.click(screen.getByRole('button', { name: 'Зарегистрироваться' }))
    expect(await screen.findByText(/Самостоятельная регистрация закрыта/)).toBeInTheDocument()
    expect(screen.queryByLabelText('Пароль')).not.toBeInTheDocument()
    expect(FakeWorker.instances).toHaveLength(0)
  })
})
