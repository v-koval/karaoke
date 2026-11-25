import { fireEvent, render, screen, within } from '@testing-library/react'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { routes } from '../App'
import { stubFetch, type RouteReply } from '../test/fetchRoutes'
import { settle } from '../test/settle'
import { stubCanvas } from './testCanvas'
import { makeRevision, PRODUCTION, REV1 } from './testFixtures'

const POST1 = `POST /v1/revisions/${REV1}/children`

function openApp(extra: Record<string, RouteReply | RouteReply[]> = {}) {
  stubFetch({
    'GET /v1/auth/me': { status: 200, body: { id: 'u1', email: 'e@example.com', role: 'editor' } },
    [`GET /v1/productions/${PRODUCTION}`]: {
      status: 200,
      body: { id: PRODUCTION, title: 'Калинка', artist: '', language: 'ru', status: 'needs_editing', created_by: 'u1', source_id: null, created_at: '2026-11-25T10:00:00Z', updated_at: '2026-11-25T10:00:00Z' },
    },
    [`GET /v1/productions/${PRODUCTION}/revisions`]: { status: 200, body: { items: [makeRevision({}, false)] } },
    [`GET /v1/revisions/${REV1}`]: { status: 200, body: makeRevision() },
    'GET /v1/productions': { status: 200, body: { items: [] } },
    ...extra,
  })
  const router = createMemoryRouter(routes, { initialEntries: [`/productions/${PRODUCTION}/editor`] })
  render(<RouterProvider router={router} />)
  return router
}

const dialog = () => screen.getByRole('dialog', { name: 'Есть несохранённые изменения' })

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'Date'] })
  stubCanvas()
  vi.stubGlobal('matchMedia', undefined)
})
afterEach(() => {
  vi.useRealTimers()
})

describe('editor navigation in the app shell', () => {
  it('blocks shell navigation links while edits are unsaved', async () => {
    const router = openApp()
    await settle()
    fireEvent.change(screen.getByLabelText('Инструмент (GM)'), { target: { value: '34' } })
    fireEvent.click(within(screen.getByRole('navigation', { name: 'Основная навигация' })).getByRole('link', { name: 'Постановки' }))
    await settle()
    expect(dialog()).toBeInTheDocument()
    expect(router.state.location.pathname).toBe(`/productions/${PRODUCTION}/editor`)
    fireEvent.click(within(dialog()).getByRole('button', { name: 'Выйти без сохранения' }))
    await settle()
    expect(router.state.location.pathname).toBe('/productions')
  })

  it('holds the 401 redirect to login until the user decides about local edits', async () => {
    const router = openApp({ [POST1]: { status: 401, body: { code: 'unauthenticated', message: 'x' } } })
    await settle()
    fireEvent.change(screen.getByLabelText('Инструмент (GM)'), { target: { value: '34' } })
    await settle(500)
    // Session expired: the editor stays mounted with its edits and the redirect is blocked.
    expect(router.state.location.pathname).toBe(`/productions/${PRODUCTION}/editor`)
    expect(dialog()).toBeInTheDocument()
    expect(screen.getByLabelText('Инструмент (GM)')).toHaveValue('34')
    expect(within(dialog()).queryByRole('button', { name: 'Сохранить и выйти' })).toBeNull()
    vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:x')
    vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {})
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
    fireEvent.click(within(dialog()).getByRole('button', { name: 'Скачать локальную копию и выйти' }))
    await settle()
    expect(click).toHaveBeenCalled()
    expect(router.state.location.pathname).toBe('/login')
    expect(screen.getByRole('heading', { name: 'Вход для персонала' })).toBeInTheDocument()
  })

  it('returns to login after staying, on the next navigation', async () => {
    const router = openApp({ [POST1]: { status: 401, body: { code: 'unauthenticated', message: 'x' } } })
    await settle()
    fireEvent.change(screen.getByLabelText('Инструмент (GM)'), { target: { value: '34' } })
    await settle(500)
    fireEvent.click(within(dialog()).getByRole('button', { name: 'Остаться' }))
    await settle()
    expect(screen.getByText(/Сессия истекла/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('link', { name: /К постановке/ }))
    await settle()
    fireEvent.click(within(dialog()).getByRole('button', { name: 'Выйти без сохранения' }))
    await settle()
    expect(router.state.location.pathname).toBe('/login')
  })
})
