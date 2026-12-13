import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import { routes } from '../App'
import { stubCanvas } from '../editor/testCanvas'
import { makeRevision, PRODUCTION } from '../editor/testFixtures'
import { callsTo, json, stubFetch } from '../test/fetchRoutes'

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

  describe('reprocess', () => {
    const OPTIONS = { whisper_model: { default: 'medium', allowed: ['medium'] }, demucs_model: { default: 'htdemucs', allowed: ['htdemucs'] },
      score_transcriber: { default: 'basic_pitch', allowed: ['basic_pitch'] } }
    const job = (over: Record<string, unknown>) => ({
      id: 'j1', production_id: PRODUCTION, revision_id: null, kind: 'transcribe_score', status: 'succeeded', progress: 100, attempts: 1, max_attempts: 3,
      available_at: '2026-11-25T10:00:00Z', lease_owner: null, lease_expires_at: null, heartbeat_at: null, warnings: null, error: null, output: null,
      created_at: '2026-11-25T10:00:00Z', updated_at: '2026-11-25T10:00:30Z', completed_at: '2026-11-25T10:00:30Z', ...over,
    })
    function renderAs(role: string, sourceId: string | null, jobs: unknown[] = [], status = 'needs_editing') {
      const mock = stubFetch({
        'GET /v1/auth/me': { status: 200, body: { id: 'u1', email: 'e@example.com', role } },
        [`GET /v1/productions/${PRODUCTION}`]: { status: 200, body: { ...production(status), source_id: sourceId } },
        'GET /v1/jobs': { status: 200, body: { items: jobs } },
        'GET /v1/pipeline/options': { status: 200, body: OPTIONS },
        [`POST /v1/productions/${PRODUCTION}/reprocess`]: { status: 202, body: job({ status: 'queued' }) },
      })
      render(<RouterProvider router={createMemoryRouter(routes, { initialEntries: [`/productions/${PRODUCTION}`] })} />)
      return mock
    }

    it('offers the panel to an editor when the production has a source', async () => {
      renderAs('editor', 'src-1')
      expect(await screen.findByRole('button', { name: 'Повторная обработка' })).toBeInTheDocument()
    })

    it('hides the panel without a source', async () => {
      renderAs('editor', null)
      await screen.findByRole('heading', { name: 'Калинка' })
      expect(screen.queryByRole('button', { name: 'Повторная обработка' })).toBeNull()
    })

    it('hides the panel from a participant', async () => {
      renderAs('participant', 'src-1')
      expect(await screen.findByRole('alert')).toHaveTextContent('Нет доступа')
      expect(screen.queryByRole('button', { name: 'Повторная обработка' })).toBeNull()
    })

    it('restarts progress polling after a start', async () => {
      const mock = renderAs('editor', 'src-1')
      await userEvent.click(await screen.findByRole('button', { name: 'Повторная обработка' }))
      const start = await screen.findByRole('button', { name: 'Запустить' })
      await waitFor(() => expect(callsTo(mock, 'GET', '/v1/jobs')).toHaveLength(1))
      await userEvent.click(start)
      await screen.findByText(/Повторная обработка запущена/)
      await waitFor(() => expect(callsTo(mock, 'GET', '/v1/jobs')).toHaveLength(2))
    })

    it('shows a failed reprocess of an editable production without a full progress bar', async () => {
      renderAs('editor', 'src-1', [job({ status: 'failed', error: { code: 'worker_error', message: 'Сбой модели' } })])
      expect(await screen.findByText('Повторная обработка не удалась, текущая версия сохранена')).toBeInTheDocument()
      expect(screen.getByText('Сбой модели')).toBeInTheDocument()
      expect(screen.queryByRole('progressbar')).toBeNull()
      expect(screen.queryByText(/Черновик готов к редактированию/)).toBeNull()
      expect(screen.getByRole('link', { name: 'Открыть редактор' })).toBeInTheDocument()
      expect(screen.queryByRole('button', { name: 'Повторить' })).toBeNull()
    })

    it('keeps saying published after a failed reprocess of a published production', async () => {
      renderAs('editor', 'src-1', [job({ status: 'failed', error: { code: 'worker_error', message: 'Сбой модели' } })], 'published')
      expect(await screen.findByText('Опубликовано · повторная обработка не удалась, текущая версия сохранена')).toBeInTheDocument()
      expect(screen.getByText('Сбой модели')).toBeInTheDocument()
      expect(screen.queryByRole('progressbar')).toBeNull()
      expect(screen.getByRole('note')).toHaveTextContent('Повторная обработка не удалась, текущая версия сохранена.')
    })

    it('does not call a failed render_package job a failed reprocess', async () => {
      renderAs('editor', 'src-1', [job({ kind: 'render_package', status: 'failed', error: { code: 'render_error', message: 'Сбой' } })])
      await screen.findByRole('link', { name: 'Открыть редактор' })
      expect(screen.queryByText('Повторная обработка не удалась, текущая версия сохранена')).toBeNull()
    })

    it('does not carry a failed reprocess notice or panel message over to another production', async () => {
      const B = '22222222-2222-4222-8222-222222222222'
      const failed = job({ status: 'failed', error: { code: 'worker_error', message: 'Сбой модели' } })
      stubFetch({
        'GET /v1/auth/me': { status: 200, body: { id: 'u1', email: 'e@example.com', role: 'editor' } },
        [`GET /v1/productions/${PRODUCTION}`]: { status: 200, body: { ...production('needs_editing'), source_id: 'src-1' } },
        [`GET /v1/productions/${B}`]: { status: 200, body: { ...production('needs_editing'), id: B, title: 'Другая', source_id: 'src-2' } },
        [`GET /v1/jobs?production_id=${PRODUCTION}`]: { status: 200, body: { items: [failed] } },
        [`GET /v1/jobs?production_id=${B}`]: { status: 200, body: { items: [] } },
        'GET /v1/pipeline/options': { status: 200, body: OPTIONS },
        [`POST /v1/productions/${PRODUCTION}/reprocess`]: { status: 202, body: job({ status: 'queued' }) },
      })
      const router = createMemoryRouter(routes, { initialEntries: [`/productions/${PRODUCTION}`] })
      render(<RouterProvider router={router} />)
      expect(await screen.findByText('Повторная обработка не удалась, текущая версия сохранена')).toBeInTheDocument()
      await userEvent.click(await screen.findByRole('button', { name: 'Повторная обработка' }))
      await userEvent.click(await screen.findByRole('button', { name: 'Запустить' }))
      await screen.findByText(/Повторная обработка запущена/)
      await act(async () => { await router.navigate(`/productions/${B}`) })
      expect(await screen.findByRole('heading', { name: 'Другая' })).toBeInTheDocument()
      expect(screen.queryByText(/Повторная обработка не удалась/)).toBeNull()
      expect(screen.queryByText(/Повторная обработка запущена/)).toBeNull()
      expect(screen.getByRole('note')).toHaveTextContent('Черновик готов к редактированию')
    })

    it('disables the panel while a job is active and enables it once the job finishes', async () => {
      const active = job({ kind: 'separate', status: 'leased', progress: 40, completed_at: null })
      const done = job({ kind: 'separate', status: 'succeeded' })
      stubFetch({
        'GET /v1/auth/me': { status: 200, body: { id: 'u1', email: 'e@example.com', role: 'editor' } },
        [`GET /v1/productions/${PRODUCTION}`]: { status: 200, body: { ...production('needs_editing'), source_id: 'src-1' } },
        'GET /v1/jobs': [{ status: 200, body: { items: [active] } }, { status: 200, body: { items: [done] } }],
      })
      render(<RouterProvider router={createMemoryRouter(routes, { initialEntries: [`/productions/${PRODUCTION}`] })} />)
      const toggle = await screen.findByRole('button', { name: 'Повторная обработка' })
      await waitFor(() => expect(toggle).toBeDisabled())
      await waitFor(() => expect(toggle).toBeEnabled(), { timeout: 6000 })
    }, 10000)
  })
})
