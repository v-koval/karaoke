import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it } from 'vitest'
import { participantAccount } from '../test/adminFixtures'
import { callsTo, stubFetch } from '../test/fetchRoutes'
import { adminUser, renderWithAuth } from '../test/participantFixtures'
import { AdminParticipantsPage } from './AdminParticipantsPage'

const LIST = 'GET /v1/admin/participants'
const CREATE = 'POST /v1/admin/participants'
const PATH = '/v1/admin/participants'

const created = participantAccount({
  id: 'user-new',
  email: 'guest@example.com',
  must_change_password: true,
  created_at: '2026-12-17T09:00:00Z',
})

async function openDialog() {
  renderWithAuth(<AdminParticipantsPage />, adminUser())
  await screen.findByText('person@example.com')
  fireEvent.click(screen.getByRole('button', { name: 'Добавить участника' }))
  return screen.getByRole('dialog', { name: 'Новый участник' })
}

beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
})

describe('Adding a participant', () => {
  it('creates the participant, shows the generated password once and puts the row on top', async () => {
    const fetchMock = stubFetch({
      [LIST]: { status: 200, body: { items: [participantAccount()] } },
      [CREATE]: { status: 201, body: { participant: created, temporary_password: 'Gx7kPq2mWz9rTb4h' } },
    })
    const dialog = await openDialog()
    expect(within(dialog).getByLabelText('Электронная почта')).toHaveFocus()

    await userEvent.type(within(dialog).getByLabelText('Электронная почта'), '  guest@example.com ')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Добавить' }))

    expect(await within(dialog).findByText('Gx7kPq2mWz9rTb4h')).toBeInTheDocument()
    expect(dialog).toHaveTextContent('показан только один раз')
    expect(within(dialog).queryByLabelText('Электронная почта')).not.toBeInTheDocument()
    const [, init] = callsTo(fetchMock, 'POST', PATH)[0]
    expect(JSON.parse(String(init!.body))).toEqual({ email: 'guest@example.com' })

    const rows = screen.getAllByRole('row').slice(1)
    expect(rows[0]).toHaveTextContent('guest@example.com')
    expect(rows[0]).toHaveTextContent('Требуется')
    expect(rows[1]).toHaveTextContent('person@example.com')
    expect(screen.getByText('guest@example.com добавлен')).toBeInTheDocument()

    fireEvent.click(within(dialog).getByRole('button', { name: 'Закрыть' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.queryByText('Gx7kPq2mWz9rTb4h')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Добавить участника' })).toHaveFocus()
    expect(localStorage.length + sessionStorage.length).toBe(0)
  })

  it('replaces the empty state with the first participant', async () => {
    stubFetch({
      [LIST]: { status: 200, body: { items: [] } },
      [CREATE]: { status: 201, body: { participant: created, temporary_password: 'Gx7kPq2mWz9rTb4h' } },
    })
    renderWithAuth(<AdminParticipantsPage />, adminUser())
    await screen.findByText('Участников пока нет.')
    fireEvent.click(screen.getByRole('button', { name: 'Добавить участника' }))
    fireEvent.change(screen.getByLabelText('Электронная почта'), { target: { value: 'guest@example.com' } })
    fireEvent.click(screen.getByRole('button', { name: 'Добавить' }))
    await screen.findByText('Gx7kPq2mWz9rTb4h')
    expect(screen.queryByText('Участников пока нет.')).not.toBeInTheDocument()
    expect(screen.getByRole('table')).toHaveTextContent('guest@example.com')
  })

  it('rejects an address without @ without calling the API', async () => {
    const fetchMock = stubFetch({ [LIST]: { status: 200, body: { items: [participantAccount()] } } })
    const dialog = await openDialog()
    fireEvent.change(within(dialog).getByLabelText('Электронная почта'), { target: { value: 'guest' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Добавить' }))
    expect(within(dialog).getByRole('alert')).toHaveTextContent('Введите корректный адрес электронной почты.')
    expect(within(dialog).getByLabelText('Электронная почта')).toHaveAttribute('aria-invalid', 'true')
    expect(callsTo(fetchMock, 'POST', PATH)).toHaveLength(0)
  })

  it.each([
    [409, 'account_exists', 'Аккаунт с этим адресом уже есть.'],
    [422, 'invalid_email', 'Введите корректный адрес электронной почты.'],
    [429, 'rate_limited', 'Слишком много запросов. Повторите позже.'],
    [500, 'internal_error', 'Не удалось добавить участника. Повторите попытку.'],
  ])('keeps the form and explains a %i %s answer', async (status, code, message) => {
    stubFetch({
      [LIST]: { status: 200, body: { items: [participantAccount()] } },
      [CREATE]: { status, body: { code, message: 'server text is never shown' } },
    })
    const dialog = await openDialog()
    fireEvent.change(within(dialog).getByLabelText('Электронная почта'), { target: { value: 'guest@example.com' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Добавить' }))
    expect(await within(dialog).findByRole('alert')).toHaveTextContent(message)
    expect(dialog).not.toHaveTextContent('server text is never shown')
    expect(within(dialog).getByLabelText('Электронная почта')).toHaveValue('guest@example.com')
    expect(screen.getAllByRole('row')).toHaveLength(2)
  })

  it('closes with Escape or Отмена without creating anything', async () => {
    const fetchMock = stubFetch({ [LIST]: { status: 200, body: { items: [participantAccount()] } } })
    let dialog = await openDialog()
    fireEvent.keyDown(dialog, { key: 'Escape' })
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Добавить участника' }))
    dialog = screen.getByRole('dialog', { name: 'Новый участник' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Отмена' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(callsTo(fetchMock, 'POST', PATH)).toHaveLength(0)
  })
})
