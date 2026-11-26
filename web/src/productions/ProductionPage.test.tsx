import { render, screen } from '@testing-library/react'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import { routes } from '../App'
import { stubCanvas } from '../editor/testCanvas'
import { makeRevision, PRODUCTION } from '../editor/testFixtures'
import { json, stubFetch } from '../test/fetchRoutes'

const production = (status: string) => ({
  id: PRODUCTION, title: 'Калинка', artist: 'Народная', language: 'ru', status, created_by: 'u1', source_id: null,
  created_at: '2026-11-25T10:00:00Z', updated_at: '2026-11-25T10:00:00Z',
})

function renderApp(path: string, status = 'needs_editing') {
  stubFetch({
    'GET /v1/auth/me': { status: 200, body: { id: 'u1', email: 'e@example.com', role: 'editor' } },
    [`GET /v1/productions/${PRODUCTION}`]: { status: 200, body: production(status) },
    'GET /v1/jobs': { status: 200, body: { items: [] } },
    [`GET /v1/productions/${PRODUCTION}/revisions`]: { status: 200, body: { items: [makeRevision({}, false)] } },
    [`GET /v1/revisions/${makeRevision().id}`]: { status: 200, body: makeRevision() },
  })
  return render(<RouterProvider router={createMemoryRouter(routes, { initialEntries: [path] })} />)
}

describe('ProductionPage', () => {
  it('links an editable production to the editor', async () => {
    renderApp(`/productions/${PRODUCTION}`)
    const link = await screen.findByRole('link', { name: 'Открыть редактор' })
    expect(link).toHaveAttribute('href', `/productions/${PRODUCTION}/editor`)
    expect(screen.queryByText(/пока недоступен/)).toBeNull()
  })

  it('does not offer the editor while processing', async () => {
    renderApp(`/productions/${PRODUCTION}`, 'processing')
    expect(await screen.findByRole('heading', { name: 'Калинка' })).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Открыть редактор' })).toBeNull()
  })

  it('offers the editor as soon as processing finishes, without a reload', async () => {
    stubFetch({
      'GET /v1/auth/me': { status: 200, body: { id: 'u1', email: 'e@example.com', role: 'editor' } },
      // page load, then the progress polls: processing, processing, needs_editing (sticky)
      [`GET /v1/productions/${PRODUCTION}`]: [
        { status: 200, body: production('processing') },
        { status: 200, body: production('processing') },
        { status: 200, body: production('needs_editing') },
      ],
      'GET /v1/jobs': { status: 200, body: { items: [] } },
    })
    render(<RouterProvider router={createMemoryRouter(routes, { initialEntries: [`/productions/${PRODUCTION}`] })} />)
    expect(await screen.findByRole('heading', { name: 'Калинка' })).toBeInTheDocument()
    const link = await screen.findByRole('link', { name: 'Открыть редактор' }, { timeout: 5000 })
    expect(link).toHaveAttribute('href', `/productions/${PRODUCTION}/editor`)
  })

  it('keeps the newest status when the initial production response arrives after the terminal progress', async () => {
    let releaseInitial: (r: Response) => void = () => {}
    const initial = new Promise<Response>((resolve) => (releaseInitial = resolve))
    let calls = 0
    stubFetch({
      'GET /v1/auth/me': { status: 200, body: { id: 'u1', email: 'e@example.com', role: 'editor' } },
      // JobProgress (a child, so its effect runs first) gets needs_editing at
      // once and stops polling; the page's own request is answered later with
      // the stale processing snapshot.
      [`GET /v1/productions/${PRODUCTION}`]: () => {
        calls += 1
        return calls === 1 ? json(200, production('needs_editing')) : initial
      },
      'GET /v1/jobs': { status: 200, body: { items: [] } },
    })
    render(<RouterProvider router={createMemoryRouter(routes, { initialEntries: [`/productions/${PRODUCTION}`] })} />)
    expect(await screen.findByText('Требуется редактирование')).toBeInTheDocument()
    releaseInitial(json(200, production('processing')))
    expect(await screen.findByRole('heading', { name: 'Калинка' })).toBeInTheDocument()
    expect(await screen.findByRole('link', { name: 'Открыть редактор' })).toHaveAttribute('href', `/productions/${PRODUCTION}/editor`)
    expect(calls).toBe(2)
  })

  it('a late initial response that is genuinely newer (e.g. failed in another tab) wins over an older progress snapshot', async () => {
    let releaseInitial: (r: Response) => void = () => {}
    const initial = new Promise<Response>((resolve) => (releaseInitial = resolve))
    let calls = 0
    stubFetch({
      'GET /v1/auth/me': { status: 200, body: { id: 'u1', email: 'e@example.com', role: 'editor' } },
      [`GET /v1/productions/${PRODUCTION}`]: () => {
        calls += 1
        return calls === 1 ? json(200, production('needs_editing')) : initial
      },
      'GET /v1/jobs': { status: 200, body: { items: [] } },
    })
    render(<RouterProvider router={createMemoryRouter(routes, { initialEntries: [`/productions/${PRODUCTION}`] })} />)
    expect(await screen.findByText('Требуется редактирование')).toBeInTheDocument()
    // Reprocessing started elsewhere after that snapshot: newer updated_at.
    releaseInitial(json(200, { ...production('processing'), updated_at: '2026-11-25T10:05:00Z' }))
    expect(await screen.findByRole('heading', { name: 'Калинка' })).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'Открыть редактор' })).toBeNull()
  })

  it('serves the editor route inside the staff shell', async () => {
    stubCanvas()
    vi.stubGlobal('matchMedia', undefined)
    renderApp(`/productions/${PRODUCTION}/editor`)
    expect(await screen.findByText('Ревизия 1 · версия 1')).toBeInTheDocument()
    expect(screen.getByRole('navigation', { name: 'Основная навигация' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Редактор: Калинка' })).toBeInTheDocument()
  })
})
