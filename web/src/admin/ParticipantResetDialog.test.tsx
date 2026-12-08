import { act, fireEvent, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { participantAccount } from '../test/adminFixtures'
import { callsTo, json, stubFetch } from '../test/fetchRoutes'
import { adminUser, renderWithAuth } from '../test/participantFixtures'
import { ParticipantResetDialog } from './ParticipantResetDialog'

const RESET = 'POST /v1/admin/participants/user-1/password-reset'
const RESET_PATH = '/v1/admin/participants/user-1/password-reset'

function secretSpies() {
  return [
    vi.spyOn(console, 'log').mockImplementation(() => {}),
    vi.spyOn(console, 'info').mockImplementation(() => {}),
    vi.spyOn(console, 'warn').mockImplementation(() => {}),
    vi.spyOn(console, 'error').mockImplementation(() => {}),
    vi.spyOn(console, 'debug').mockImplementation(() => {}),
    vi.spyOn(Storage.prototype, 'setItem'),
  ]
}

function renderDialog(onClose = vi.fn()) {
  return { onClose, ...renderWithAuth(<ParticipantResetDialog account={participantAccount({})} onClose={onClose} />, adminUser()) }
}

function submit(password: string) {
  fireEvent.change(screen.getByLabelText('Временный пароль'), { target: { value: password } })
  fireEvent.click(screen.getByRole('button', { name: 'Сбросить пароль' }))
}

beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
})

describe('ParticipantResetDialog', () => {
  it('shows reset password only until dialog closes', async () => {
    stubFetch({ [RESET]: { status: 200, body: { temporary_password: 'temporary-pass-12' } } })
    const onClose = vi.fn()
    renderWithAuth(<ParticipantResetDialog account={participantAccount({})} onClose={onClose} />, adminUser())
    fireEvent.change(screen.getByLabelText('Временный пароль'), { target: { value: 'temporary-pass-12' } })
    fireEvent.click(screen.getByRole('button', { name: 'Сбросить пароль' }))
    expect(await screen.findByText('temporary-pass-12')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Закрыть' }))
    expect(screen.queryByText('temporary-pass-12')).not.toBeInTheDocument()
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('is an accessible modal with a labelled, initially focused password input', () => {
    stubFetch({})
    renderDialog()
    const dialog = screen.getByRole('dialog', { name: 'Сброс пароля участника' })
    expect(dialog).toHaveAttribute('aria-modal', 'true')
    expect(dialog).toHaveTextContent('person@example.com')
    expect(screen.getByLabelText('Временный пароль')).toHaveFocus()
    expect(screen.getByLabelText('Временный пароль')).toHaveAttribute('autocomplete', 'off')
  })

  it('replaces the form with the returned password, a revocation warning and no show-again action', async () => {
    stubFetch({ [RESET]: { status: 200, body: { temporary_password: 'server-temporary-12' } } })
    renderDialog()

    submit('temporary-pass-12')

    expect(await screen.findByText('server-temporary-12')).toBeInTheDocument()
    expect(screen.queryByLabelText('Временный пароль')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Сбросить пароль' })).not.toBeInTheDocument()
    expect(screen.getByRole('dialog')).toHaveTextContent('Все прежние сеансы участника завершены')
    expect(screen.getByRole('dialog')).toHaveTextContent('при входе потребуется сменить пароль')
    expect(screen.getByRole('dialog')).toHaveTextContent('показан только один раз')
    expect(screen.queryByRole('button', { name: /Показать/ })).not.toBeInTheDocument()
  })

  it.each([
    ['11 characters', 'a'.repeat(11)],
    ['129 Unicode characters', '🔐'.repeat(129)],
  ])('rejects %s without calling the API', (_, password) => {
    const fetchMock = stubFetch({ [RESET]: { status: 200, body: { temporary_password: 'x' } } })
    renderDialog()

    submit(password)

    expect(screen.getByRole('alert')).toHaveTextContent('Пароль должен содержать от 12 до 128 символов.')
    expect(callsTo(fetchMock, 'POST', RESET_PATH)).toHaveLength(0)
  })

  it.each([
    ['12 characters', 'a'.repeat(12)],
    ['128 Unicode characters', '🔐'.repeat(128)],
  ])('accepts %s', async (_, password) => {
    const fetchMock = stubFetch({ [RESET]: { status: 200, body: { temporary_password: password } } })
    renderDialog()

    submit(password)

    expect(await screen.findByText(password)).toBeInTheDocument()
    const [, init] = callsTo(fetchMock, 'POST', RESET_PATH)[0]
    expect(JSON.parse(String(init?.body))).toEqual({ new_temporary_password: password })
  })

  it('disables the form while pending and sends one request', async () => {
    let resolve!: (response: Response) => void
    const fetchMock = stubFetch({ [RESET]: () => new Promise<Response>((r) => (resolve = r)) })
    renderDialog()

    submit('temporary-pass-12')
    const button = screen.getByRole('button', { name: 'Сброс…' })
    expect(button).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Закрыть' })).toBeDisabled()
    fireEvent.click(button)
    fireEvent.submit(screen.getByLabelText('Временный пароль'))
    expect(callsTo(fetchMock, 'POST', RESET_PATH)).toHaveLength(1)

    await act(async () => resolve(json(200, { temporary_password: 'temporary-pass-12' })))
    expect(await screen.findByText('temporary-pass-12')).toBeInTheDocument()
  })

  it.each([
    [500, 'internal_error', 'pq: secret database detail', 'Не удалось сбросить пароль. Повторите попытку.'],
    [422, 'invalid_password', 'secret validation detail', 'Пароль должен содержать от 12 до 128 символов.'],
    [400, 'invalid_request', 'secret request detail', 'Не удалось сбросить пароль. Повторите попытку.'],
  ])('shows its own generic retryable error for %s and never the server message', async (status, code, message, expected) => {
    const fetchMock = stubFetch({
      [RESET]: [
        { status, body: { code, message } },
        { status: 200, body: { temporary_password: 'temporary-pass-12' } },
      ],
    })
    renderDialog()

    submit('temporary-pass-12')

    expect(await screen.findByRole('alert')).toHaveTextContent(expected)
    expect(screen.queryByText(new RegExp(message))).not.toBeInTheDocument()
    expect(screen.queryByText('temporary-pass-12')).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Сбросить пароль' }))
    expect(await screen.findByText('temporary-pass-12')).toBeInTheDocument()
    expect(callsTo(fetchMock, 'POST', RESET_PATH)).toHaveLength(2)
  })

  it('reports rate limiting without revealing details', async () => {
    stubFetch({ [RESET]: { status: 429, body: { code: 'rate_limited', message: 'secret limiter detail' } } })
    renderDialog()
    submit('temporary-pass-12')
    expect(await screen.findByRole('alert')).toHaveTextContent('Слишком много запросов. Повторите позже.')
  })

  it('includes the Retry-After delay in the rate-limit message', async () => {
    stubFetch({
      [RESET]: () =>
        new Response(JSON.stringify({ code: 'rate_limited', message: 'secret' }), {
          status: 429,
          headers: { 'Content-Type': 'application/json', 'Retry-After': '42' },
        }),
    })
    renderDialog()
    submit('temporary-pass-12')
    expect(await screen.findByRole('alert')).toHaveTextContent('Слишком много запросов. Повторите через 42 с.')
  })

  it('reports a vanished participant once, offers no retry and notifies the caller', async () => {
    const fetchMock = stubFetch({ [RESET]: { status: 404, body: { code: 'not_found', message: 'secret detail' } } })
    const onGone = vi.fn()
    renderWithAuth(
      <ParticipantResetDialog account={participantAccount({})} onClose={vi.fn()} onGone={onGone} />,
      adminUser(),
    )
    submit('temporary-pass-12')
    expect(await screen.findByRole('alert')).toHaveTextContent('Участник больше не найден и убран из списка.')
    expect(onGone).toHaveBeenCalledWith('user-1')
    expect(screen.queryByRole('button', { name: 'Сбросить пароль' })).not.toBeInTheDocument()
    expect(screen.queryByLabelText('Временный пароль')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Закрыть' })).toHaveFocus()
    expect(screen.queryByText(/secret detail/)).not.toBeInTheDocument()
    expect(callsTo(fetchMock, 'POST', RESET_PATH)).toHaveLength(1)
  })

  it('moves focus to the issued password after success', async () => {
    stubFetch({ [RESET]: { status: 200, body: { temporary_password: 'server-temporary-12' } } })
    renderDialog()
    submit('temporary-pass-12')
    const secret = await screen.findByText('server-temporary-12')
    expect(secret).toHaveFocus()
    expect(secret).toHaveAttribute('tabindex', '-1')
  })

  it('keeps password managers away from the temporary password input', () => {
    stubFetch({})
    renderDialog()
    const input = screen.getByLabelText('Временный пароль')
    expect(input).toHaveAttribute('data-1p-ignore')
    expect(input).toHaveAttribute('data-lpignore', 'true')
  })

  it('aborts a pending reset when the dialog unmounts', async () => {
    const errors = vi.spyOn(console, 'error').mockImplementation(() => {})
    let signal: AbortSignal | undefined
    const fetchMock = stubFetch({})
    fetchMock.mockImplementation(async (_input: RequestInfo | URL, init: RequestInit = {}) => {
      signal = init.signal ?? undefined
      return new Promise<Response>(() => {})
    })
    const { unmount, auth } = renderDialog()
    submit('temporary-pass-12')
    expect(signal).toBeDefined()
    expect(signal!.aborted).toBe(false)

    unmount()

    expect(signal!.aborted).toBe(true)
    await act(async () => {})
    expect(auth.expire).not.toHaveBeenCalled()
    expect(errors).not.toHaveBeenCalled()
  })

  it.each([
    [401, 'unauthenticated'],
    [403, 'account_disabled'],
  ])('expires the session on %s %s', async (status, code) => {
    stubFetch({ [RESET]: { status, body: { code, message: 'private' } } })
    const { auth } = renderDialog()
    submit('temporary-pass-12')
    await vi.waitFor(() => expect(auth.expire).toHaveBeenCalledTimes(1))
    expect(screen.queryByText('private')).not.toBeInTheDocument()
  })

  it('does not expire the session on a role 403 and reports missing permission', async () => {
    stubFetch({ [RESET]: { status: 403, body: { code: 'forbidden', message: 'private' } } })
    const { auth } = renderDialog()
    submit('temporary-pass-12')
    expect(await screen.findByRole('alert')).toHaveTextContent('Недостаточно прав.')
    expect(auth.expire).not.toHaveBeenCalled()
  })

  it('never writes the temporary password to storage or the console', async () => {
    const spies = secretSpies()
    stubFetch({ [RESET]: { status: 200, body: { temporary_password: 'server-temporary-12' } } })
    renderDialog()

    submit('typed-temporary-12')
    expect(await screen.findByText('server-temporary-12')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Закрыть' }))

    for (const spy of spies) {
      expect(JSON.stringify(spy.mock.calls)).not.toMatch(/temporary-12/)
    }
    expect(localStorage.length).toBe(0)
    expect(sessionStorage.length).toBe(0)
    expect(document.cookie).not.toMatch(/temporary-12/)
  })

  it('closes on Escape and traps Tab and Shift+Tab inside the dialog', async () => {
    stubFetch({})
    const { onClose } = renderDialog()
    const user = userEvent.setup()
    const input = screen.getByLabelText('Временный пароль')
    const close = screen.getByRole('button', { name: 'Закрыть' })

    close.focus()
    await user.tab()
    expect(input).toHaveFocus()
    await user.tab({ shift: true })
    expect(close).toHaveFocus()

    fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape' })
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('restores focus to the opener and clears the typed password when closed', async () => {
    stubFetch({})
    function Harness() {
      const [open, setOpen] = useState(false)
      return (
        <>
          <button type="button" onClick={() => setOpen(true)}>
            Открыть
          </button>
          {open && <ParticipantResetDialog account={participantAccount({})} onClose={() => setOpen(false)} />}
        </>
      )
    }
    renderWithAuth(<Harness />, adminUser())
    const user = userEvent.setup()
    const opener = screen.getByRole('button', { name: 'Открыть' })

    await user.click(opener)
    await user.type(screen.getByLabelText('Временный пароль'), 'typed-secret-12')
    await user.keyboard('{Escape}')

    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(opener).toHaveFocus()
    await user.click(opener)
    expect(screen.getByLabelText('Временный пароль')).toHaveValue('')
  })
})
