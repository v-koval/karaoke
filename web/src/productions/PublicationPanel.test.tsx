import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { describe, expect, it } from 'vitest'
import { routes } from '../App'
import { PRODUCTION } from '../editor/testFixtures'
import { callsTo, json, stubFetch } from '../test/fetchRoutes'

const base = {
  id: PRODUCTION, title: 'Калинка', artist: 'Народная', language: 'ru', status: 'published', created_by: 'u1',
  source_id: null, created_at: '2026-11-25T10:00:00Z', updated_at: '2026-11-25T10:00:00Z',
}
const published = { ...base, has_packages: true, unpublished_at: null }
const unpublished = { ...base, has_packages: true, unpublished_at: '2026-12-17T09:30:00Z' }
const draft = { ...base, status: 'needs_editing', has_packages: false, unpublished_at: null }

const me = (role: string) => ({ status: 200, body: { id: 'u1', email: 'a@example.com', role } })

function renderPage(role: string, production: object, extra: Parameters<typeof stubFetch>[0] = {}) {
  const fetchMock = stubFetch({
    'GET /v1/auth/me': me(role),
    [`GET /v1/productions/${PRODUCTION}`]: { status: 200, body: production },
    'GET /v1/jobs': { status: 200, body: { items: [] } },
    'GET /v1/productions': { status: 200, body: { items: [] } },
    ...extra,
  })
  const router = createMemoryRouter(routes, { initialEntries: [`/productions/${PRODUCTION}`] })
  render(<RouterProvider router={router} />)
  return { fetchMock, router }
}

describe('PublicationPanel', () => {
  it('is not shown to editors', async () => {
    renderPage('editor', published)
    expect(await screen.findByRole('heading', { name: 'Калинка' })).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Публикация' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Снять с публикации' })).toBeNull()
  })

  it('offers only unpublishing for a production in the catalog', async () => {
    renderPage('admin', published)
    expect(await screen.findByRole('button', { name: 'Снять с публикации' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Удалить постановку' })).toBeNull()
    expect(screen.getByText(/участники видят её в каталоге/)).toBeInTheDocument()
  })

  it('unpublishes after confirmation and then offers return and delete', async () => {
    const { fetchMock } = renderPage('admin', published, {
      [`POST /v1/productions/${PRODUCTION}/unpublish`]: { status: 200, body: unpublished },
    })
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Снять с публикации' }))
    const dialog = screen.getByRole('dialog', { name: 'Снятие с публикации' })
    expect(dialog).toHaveTextContent('можно вернуть в каталог')
    await user.click(screen.getAllByRole('button', { name: 'Снять с публикации' }).find((b) => dialog.contains(b))!)
    expect(await screen.findByRole('button', { name: 'Вернуть в каталог' })).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(screen.getByRole('button', { name: 'Удалить постановку' })).toBeInTheDocument()
    expect(screen.getByText(/Снята с публикации/)).toBeInTheDocument()
    expect(callsTo(fetchMock, 'POST', `/v1/productions/${PRODUCTION}/unpublish`)).toHaveLength(1)
  })

  it('cancelling the unpublish dialog sends nothing', async () => {
    const { fetchMock } = renderPage('admin', published)
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Снять с публикации' }))
    await user.click(screen.getByRole('button', { name: 'Отмена' }))
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(callsTo(fetchMock, 'POST', `/v1/productions/${PRODUCTION}/unpublish`)).toHaveLength(0)
  })

  it('returns an unpublished production to the catalog', async () => {
    renderPage('admin', unpublished, {
      [`POST /v1/productions/${PRODUCTION}/republish`]: { status: 200, body: published },
    })
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Вернуть в каталог' }))
    expect(await screen.findByRole('button', { name: 'Снять с публикации' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Удалить постановку' })).toBeNull()
    expect(screen.getByText('Постановка возвращена в каталог участников.')).toBeInTheDocument()
  })

  it('deletes only after the title is typed and goes back to the list', async () => {
    const { fetchMock, router } = renderPage('admin', unpublished, {
      [`DELETE /v1/productions/${PRODUCTION}`]: () => new Response(null, { status: 204 }),
    })
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Удалить постановку' }))
    const dialog = screen.getByRole('dialog', { name: 'Удаление постановки' })
    expect(dialog).toHaveTextContent('безвозвратно')
    const confirm = screen.getByRole('button', { name: 'Удалить навсегда' })
    expect(confirm).toBeDisabled()
    const input = screen.getByLabelText('Введите название постановки, чтобы подтвердить')
    expect(input).toHaveFocus()
    await user.type(input, 'Калин')
    expect(confirm).toBeDisabled()
    await user.type(input, 'ка ')
    expect(confirm).toBeEnabled()
    await user.click(confirm)
    await waitFor(() => expect(router.state.location.pathname).toBe('/productions'))
    expect(await screen.findByText('Постановка «Калинка» удалена.')).toBeInTheDocument()
    expect(callsTo(fetchMock, 'DELETE', `/v1/productions/${PRODUCTION}`)).toHaveLength(1)
  })

  it('offers deleting a production that was never published', async () => {
    renderPage('admin', draft)
    expect(await screen.findByRole('button', { name: 'Удалить постановку' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Снять с публикации' })).toBeNull()
    expect(screen.getByText('Постановка ещё не опубликована.')).toBeInTheDocument()
  })

  it('explains a server refusal inside the dialog', async () => {
    renderPage('admin', draft, {
      [`DELETE /v1/productions/${PRODUCTION}`]: () =>
        json(409, { code: 'published', message: 'Take the production out of the catalog before deleting it' }),
    })
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Удалить постановку' }))
    await user.type(screen.getByLabelText('Введите название постановки, чтобы подтвердить'), 'калинка')
    await user.click(screen.getByRole('button', { name: 'Удалить навсегда' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Сначала снимите её с публикации')
    expect(screen.getByRole('dialog', { name: 'Удаление постановки' })).toBeInTheDocument()
  })

  it('closes the dialog with Escape', async () => {
    renderPage('admin', unpublished)
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Удалить постановку' }))
    await user.keyboard('{Escape}')
    expect(screen.queryByRole('dialog')).toBeNull()
  })
})
