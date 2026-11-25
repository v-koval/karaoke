import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import { AppRoutes } from '../App'
import { AuthProvider } from '../auth/AuthProvider'
import { stubCanvas } from '../editor/testCanvas'
import { makeRevision, PRODUCTION } from '../editor/testFixtures'
import { stubFetch } from '../test/fetchRoutes'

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
  return render(
    <MemoryRouter initialEntries={[path]}>
      <AuthProvider>
        <AppRoutes />
      </AuthProvider>
    </MemoryRouter>,
  )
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

  it('serves the editor route inside the staff shell', async () => {
    stubCanvas()
    vi.stubGlobal('matchMedia', undefined)
    renderApp(`/productions/${PRODUCTION}/editor`)
    expect(await screen.findByText('Ревизия 1 · версия 1')).toBeInTheDocument()
    expect(screen.getByRole('navigation', { name: 'Основная навигация' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Редактор: Калинка' })).toBeInTheDocument()
  })
})
