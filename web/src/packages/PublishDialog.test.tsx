import { fireEvent, render, screen, within } from '@testing-library/react'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { routes } from '../App'
import { makeRevision, makeScore, PRODUCTION, REV1, REV2 } from '../editor/testFixtures'
import { stubCanvas } from '../editor/testCanvas'
import type { Score } from '../editor/types'
import { callsTo, stubFetch, type RouteReply } from '../test/fetchRoutes'
import { settle } from '../test/settle'
import { audibleNoteCount, PublishDialog, type PublishDialogProps } from './PublishDialog'

const SF = '6a7b8c9d-0e1f-4a2b-8c3d-4e5f6a7b8c9d'
const JOB = '9f8e7d6c-5b4a-4392-8170-6f5e4d3c2b1a'
const PKG = '7c6b5a49-3827-4615-8a4b-3c2d1e0f9a8b'
const SOUNDFONTS = { status: 200, body: { items: [{ id: SF, name: 'GeneralUser', version: '2.0', license_text: 'x', sha256: 'a'.repeat(64), size_bytes: 10, created_by: 'u', created_at: '' }] } }
const JOBS = 'GET /v1/jobs'
const RENDER1 = `POST /v1/revisions/${REV1}/render`

const job = (status: string, progress = 0, extra: Record<string, unknown> = {}) => ({
  id: JOB, production_id: PRODUCTION, revision_id: REV1, kind: 'render_package', status, progress,
  attempts: 1, max_attempts: 3, available_at: '', lease_owner: null, lease_expires_at: null, heartbeat_at: null,
  warnings: null, error: null, output: null, created_at: '', updated_at: '', completed_at: null, ...extra,
})
const jobs = (...items: object[]) => ({ status: 200, body: { items } })
const accepted = { status: 202, body: { job: { id: JOB, production_id: PRODUCTION, revision_id: REV1, kind: 'render_package', status: 'queued', input_hash: 'x', created_at: '' }, package: null, created: true, render_config_hash: 'h' } }
const pkg = (over: Record<string, unknown> = {}) => ({
  id: PKG, production_id: PRODUCTION, revision_id: REV1, version: 1, render_config_hash: 'h', soundfont_id: SF,
  duration_ms: 5000, created_by: 'u1', created_at: '2026-11-26T10:00:00Z', ...over,
})

const saveNow = vi.fn(() => Promise.resolve())
const onClose = vi.fn()

function silentScore(): Score {
  const s = makeScore()
  s.tracks[0].muted = true
  s.tracks[1].volume = 0
  return s
}

async function open(routes: Record<string, RouteReply | RouteReply[]> = {}, props: Partial<PublishDialogProps> = {}) {
  const fetchMock = stubFetch({ 'GET /v1/soundfonts': SOUNDFONTS, [JOBS]: jobs(), ...routes })
  const element = (
    <PublishDialog
      productionId={PRODUCTION}
      score={makeScore()}
      dirty={false}
      saveNow={saveNow}
      latestRevisionId={() => REV1}
      onClose={onClose}
      {...props}
    />
  )
  const router = createMemoryRouter([{ path: '*', element }], { initialEntries: ['/editor'] })
  const view = render(<RouterProvider router={router} />)
  await settle()
  return { fetchMock, router, ...view }
}

const reviewBox = () => screen.getByRole('checkbox', { name: /Я прослушал/ })
const silenceBox = () => screen.queryByRole('checkbox', { name: /Тишина намеренная/ })
const publishButton = () => screen.getByRole('button', { name: 'Отрендерить и опубликовать' })
const chooseSoundFont = () => fireEvent.change(screen.getByLabelText('SoundFont'), { target: { value: SF } })
function confirmAll() {
  chooseSoundFont()
  fireEvent.click(reviewBox())
}
const bodyOf = (call: unknown[]) => JSON.parse(String((call[1] as RequestInit).body))

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'Date'] })
  saveNow.mockReset()
  saveNow.mockImplementation(() => Promise.resolve())
  onClose.mockReset()
})
afterEach(() => {
  vi.useRealTimers()
})

describe('audibleNoteCount', () => {
  it('counts notes of unmuted tracks with volume above zero, like the server', () => {
    expect(audibleNoteCount(makeScore())).toBe(3)
    expect(audibleNoteCount(silentScore())).toBe(0)
    expect(audibleNoteCount(null)).toBe(0)
  })
})

describe('PublishDialog confirmation', () => {
  it('requires an explicit review and a SoundFont; nothing is preselected', async () => {
    await open()
    expect(screen.getByRole('dialog', { name: 'Публикация пакета' })).toBeInTheDocument()
    expect(reviewBox()).not.toBeChecked()
    expect(screen.getByLabelText('SoundFont')).toHaveValue('')
    expect(silenceBox()).toBeNull()
    expect(publishButton()).toBeDisabled()
    chooseSoundFont()
    expect(publishButton()).toBeDisabled()
    fireEvent.click(reviewBox())
    expect(publishButton()).toBeEnabled()
  })

  it('posts reviewed true and allow_empty_score false for an audible score', async () => {
    const { fetchMock } = await open({ [RENDER1]: accepted, [JOBS]: [jobs(), jobs(job('queued'))] })
    confirmAll()
    fireEvent.click(publishButton())
    await settle()
    const post = callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/render`)
    expect(post).toHaveLength(1)
    expect(bodyOf(post[0])).toEqual({ soundfont_id: SF, reviewed: true, allow_empty_score: false })
  })

  it('requires the intentional-silence confirmation for a score without audible notes', async () => {
    const { fetchMock } = await open({ [RENDER1]: accepted }, { score: silentScore() })
    confirmAll()
    expect(silenceBox()).not.toBeChecked()
    expect(publishButton()).toBeDisabled()
    fireEvent.click(silenceBox()!)
    expect(publishButton()).toBeEnabled()
    fireEvent.click(publishButton())
    await settle()
    expect(bodyOf(callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/render`)[0])).toEqual({ soundfont_id: SF, reviewed: true, allow_empty_score: true })
  })

  it('saves pending edits first and renders the latest current revision', async () => {
    let latest = REV1
    saveNow.mockImplementation(() => {
      latest = REV2
      return Promise.resolve()
    })
    const { fetchMock } = await open({ [`POST /v1/revisions/${REV2}/render`]: accepted }, { dirty: true, latestRevisionId: () => latest })
    confirmAll()
    fireEvent.click(publishButton())
    await settle()
    expect(saveNow).toHaveBeenCalledTimes(1)
    expect(callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/render`)).toHaveLength(0)
    expect(callsTo(fetchMock, 'POST', `/v1/revisions/${REV2}/render`)).toHaveLength(1)
  })

  it('does not render when saving fails', async () => {
    saveNow.mockImplementation(() => Promise.reject(new Error('invalid')))
    const { fetchMock } = await open({}, { dirty: true })
    confirmAll()
    fireEvent.click(publishButton())
    await settle()
    expect(callsTo(fetchMock, 'POST', RENDER1.slice(5))).toHaveLength(0)
    expect(screen.getByRole('alert')).toHaveTextContent('Не удалось сохранить правки')
    expect(reviewBox()).toBeChecked()
  })

  it.each([
    ['review_required', 422, /подтвердите проверку/i],
    ['stale_revision', 409, /более новая ревизия/i],
    ['empty_score', 422, /нет слышимых нот/i],
    ['invalid_soundfont', 422, /SoundFont недоступен/i],
  ])('shows %s without losing the form', async (code, status, text) => {
    await open({ [RENDER1]: { status, body: { code, message: 'server text' } } })
    confirmAll()
    fireEvent.click(publishButton())
    await settle()
    expect(screen.getByRole('alert')).toHaveTextContent(text)
    expect(reviewBox()).toBeChecked()
    expect(screen.getByLabelText('SoundFont')).toHaveValue(SF)
    expect(publishButton()).toBeEnabled()
    expect(saveNow).not.toHaveBeenCalled()
  })

  it('reports a forbidden render', async () => {
    await open({ [RENDER1]: { status: 403, body: { code: 'forbidden', message: 'x' } } })
    confirmAll()
    fireEvent.click(publishButton())
    await settle()
    expect(screen.getByRole('alert')).toHaveTextContent('Недостаточно прав')
  })
})

describe('PublishDialog rendering', () => {
  it('polls only the render_package job, shows progress and links to the published package', async () => {
    const preview = { ...job('leased', 90), id: 'aaaaaaaa-0000-4000-8000-000000000001', kind: 'render_preview' }
    const { fetchMock } = await open({
      [RENDER1]: accepted,
      [JOBS]: [jobs(), jobs(preview, job('leased', 40)), jobs(preview, job('succeeded', 100, { output: { published_package_id: PKG } }))],
    })
    confirmAll()
    fireEvent.click(publishButton())
    await settle()
    await settle(1000)
    expect(screen.getByRole('progressbar', { name: 'Рендер пакета' })).toHaveAttribute('aria-valuenow', '40')
    await settle(1000)
    const link = screen.getByRole('link', { name: 'Открыть опубликованный пакет' })
    expect(link).toHaveAttribute('href', `/packages/${PKG}`)
    const polls = callsTo(fetchMock, 'GET', '/v1/jobs').length
    await settle(5000)
    expect(callsTo(fetchMock, 'GET', '/v1/jobs')).toHaveLength(polls)
  })

  it('finds the package in the refreshed list when the job output has no package id', async () => {
    await open({
      [RENDER1]: accepted,
      [JOBS]: [jobs(), jobs(job('succeeded', 100, { output: {} }))],
      [`GET /v1/productions/${PRODUCTION}/packages`]: { status: 200, body: { items: [pkg({ id: 'bbbbbbbb-0000-4000-8000-000000000002', revision_id: REV2 }), pkg()] } },
    })
    confirmAll()
    fireEvent.click(publishButton())
    await settle()
    await settle(1000)
    expect(screen.getByRole('link', { name: 'Открыть опубликованный пакет' })).toHaveAttribute('href', `/packages/${PKG}`)
  })

  it('links at once when this revision and configuration are already published', async () => {
    await open({ [RENDER1]: { status: 200, body: { job: null, package: pkg(), created: false, render_config_hash: 'h' } } })
    confirmAll()
    fireEvent.click(publishButton())
    await settle()
    expect(screen.getByRole('link', { name: 'Открыть опубликованный пакет' })).toHaveAttribute('href', `/packages/${PKG}`)
  })

  it('cancels an active render', async () => {
    const { fetchMock } = await open({
      [RENDER1]: accepted,
      [JOBS]: [jobs(), jobs(job('leased', 20))],
      [`POST /v1/jobs/${JOB}/cancel`]: { status: 200, body: job('cancelled') },
    })
    confirmAll()
    fireEvent.click(publishButton())
    await settle()
    await settle(1000)
    fireEvent.click(screen.getByRole('button', { name: 'Отменить рендер' }))
    await settle()
    expect(callsTo(fetchMock, 'POST', `/v1/jobs/${JOB}/cancel`)).toHaveLength(1)
    expect(screen.getByRole('alert')).toHaveTextContent('Рендер отменён')
    const polls = callsTo(fetchMock, 'GET', '/v1/jobs').length
    await settle(5000)
    expect(callsTo(fetchMock, 'GET', '/v1/jobs')).toHaveLength(polls)
  })

  it('shows a failed render and retries the job', async () => {
    const { fetchMock } = await open({
      [RENDER1]: accepted,
      [JOBS]: [jobs(), jobs(job('failed', 30, { error: { code: 'render_failed', message: 'FluidSynth crashed' } })), jobs(job('succeeded', 100, { output: { published_package_id: PKG } }))],
      [`POST /v1/jobs/${JOB}/retry`]: { status: 200, body: job('queued') },
    })
    confirmAll()
    fireEvent.click(publishButton())
    await settle()
    await settle(1000)
    expect(screen.getByRole('alert')).toHaveTextContent('Рендер не удался: FluidSynth crashed')
    fireEvent.click(screen.getByRole('button', { name: 'Повторить рендер' }))
    await settle()
    await settle(1000)
    expect(callsTo(fetchMock, 'POST', `/v1/jobs/${JOB}/retry`)).toHaveLength(1)
    expect(screen.getByRole('link', { name: 'Открыть опубликованный пакет' })).toBeInTheDocument()
  })

  it('resumes tracking an active render_package job when opened', async () => {
    await open({ [JOBS]: jobs(job('leased', 55)) })
    expect(screen.getByRole('progressbar', { name: 'Рендер пакета' })).toHaveAttribute('aria-valuenow', '55')
    expect(screen.getByRole('button', { name: 'Отменить рендер' })).toBeInTheDocument()
  })

  it('stops polling when closed', async () => {
    const { fetchMock, unmount } = await open({ [RENDER1]: accepted, [JOBS]: [jobs(), jobs(job('leased', 20))] })
    confirmAll()
    fireEvent.click(publishButton())
    await settle()
    await settle(1000)
    unmount()
    const polls = callsTo(fetchMock, 'GET', '/v1/jobs').length
    await settle(5000)
    expect(callsTo(fetchMock, 'GET', '/v1/jobs')).toHaveLength(polls)
  })

  it('closes with Escape while idle', async () => {
    await open()
    fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape' })
    expect(onClose).toHaveBeenCalled()
  })
})

describe('PublishDialog focus', () => {
  const dialog = () => screen.getByRole('dialog', { name: 'Публикация пакета' })
  const tab = (shiftKey = false) => fireEvent.keyDown(document.activeElement ?? document.body, { key: 'Tab', shiftKey })

  it('focuses the dialog itself on open, even while SoundFonts are still loading', async () => {
    const fetchMock = stubFetch({ 'GET /v1/soundfonts': () => new Promise<Response>(() => {}), [JOBS]: jobs() })
    const router = createMemoryRouter([{
      path: '*',
      element: <PublishDialog productionId={PRODUCTION} score={makeScore()} dirty={false} saveNow={saveNow} latestRevisionId={() => REV1} onClose={onClose} />,
    }])
    render(<RouterProvider router={router} />)
    await settle()
    expect(fetchMock).toHaveBeenCalled()
    expect(screen.getByLabelText('SoundFont')).toBeDisabled()
    expect(document.activeElement).toBe(dialog())
    fireEvent.keyDown(document.activeElement!, { key: 'Escape' })
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('keeps Tab and Shift+Tab inside the dialog', async () => {
    await open()
    const select = screen.getByLabelText('SoundFont')
    const closeButton = screen.getByRole('button', { name: 'Закрыть' })
    expect(document.activeElement).toBe(dialog())
    // Shift+Tab from the dialog container wraps to the last control.
    tab(true)
    expect(document.activeElement).toBe(closeButton)
    // Tab from the last control wraps to the first.
    tab()
    expect(document.activeElement).toBe(select)
    tab(true)
    expect(document.activeElement).toBe(closeButton)
  })

  it('skips disabled controls when wrapping', async () => {
    await open()
    // The publish button is disabled until confirmed: Shift+Tab from the
    // first control lands on the last enabled one.
    screen.getByLabelText('SoundFont').focus()
    tab(true)
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Закрыть' }))
  })

  it('does not pull focus back from a dialog stacked above it (the editor leave dialog)', async () => {
    await open({ [RENDER1]: accepted, [JOBS]: [jobs(), jobs(job('leased', 20)), jobs(job('leased', 60))] })
    confirmAll()
    fireEvent.click(publishButton())
    await settle()
    await settle(1000)
    const above = document.createElement('button')
    document.body.appendChild(above)
    try {
      above.focus()
      await settle(1000)
      expect(screen.getByRole('progressbar', { name: 'Рендер пакета' })).toHaveAttribute('aria-valuenow', '60')
      expect(document.activeElement).toBe(above)
    } finally {
      above.remove()
    }
  })

  it('keeps focus inside when the focused control disappears during rendering', async () => {
    await open({ [RENDER1]: accepted, [JOBS]: [jobs(), jobs(job('leased', 20))] })
    confirmAll()
    publishButton().focus()
    fireEvent.click(publishButton())
    await settle()
    await settle(1000)
    expect(screen.queryByRole('button', { name: 'Отрендерить и опубликовать' })).toBeNull()
    expect(dialog().contains(document.activeElement)).toBe(true)
  })
})

describe('publishing from the editor', () => {
  beforeEach(() => {
    stubCanvas()
    vi.stubGlobal('matchMedia', undefined)
  })

  it('opens the publish dialog from the editor and navigates to the package after publication', async () => {
    stubFetch({
      'GET /v1/auth/me': { status: 200, body: { id: 'u1', email: 'e@example.com', role: 'editor' } },
      [`GET /v1/productions/${PRODUCTION}`]: {
        status: 200,
        body: { id: PRODUCTION, title: 'Калинка', artist: '', language: 'ru', status: 'needs_editing', created_by: 'u1', source_id: null, created_at: '2026-11-25T10:00:00Z', updated_at: '2026-11-25T10:00:00Z' },
      },
      [`GET /v1/productions/${PRODUCTION}/revisions`]: { status: 200, body: { items: [makeRevision({}, false)] } },
      [`GET /v1/revisions/${REV1}`]: { status: 200, body: makeRevision() },
      'GET /v1/soundfonts': SOUNDFONTS,
      [JOBS]: [jobs(), jobs(job('succeeded', 100, { output: { published_package_id: PKG } }))],
      [RENDER1]: accepted,
      [`GET /v1/packages/${PKG}`]: { status: 404, body: { code: 'not_found', message: 'x' } },
    })
    const router = createMemoryRouter(routes, { initialEntries: [`/productions/${PRODUCTION}/editor`] })
    render(<RouterProvider router={router} />)
    await settle()
    fireEvent.click(screen.getByRole('button', { name: 'Опубликовать…' }))
    await settle()
    const dialog = screen.getByRole('dialog', { name: 'Публикация пакета' })
    fireEvent.change(within(dialog).getByLabelText('SoundFont'), { target: { value: SF } })
    fireEvent.click(within(dialog).getByRole('checkbox', { name: /Я прослушал/ }))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Отрендерить и опубликовать' }))
    await settle()
    await settle(1000)
    fireEvent.click(screen.getByRole('link', { name: 'Открыть опубликованный пакет' }))
    await settle()
    expect(router.state.location.pathname).toBe(`/packages/${PKG}`)
  })

  it('returns focus to the publish trigger when the dialog closes', async () => {
    stubFetch({
      'GET /v1/auth/me': { status: 200, body: { id: 'u1', email: 'e@example.com', role: 'editor' } },
      [`GET /v1/productions/${PRODUCTION}`]: {
        status: 200,
        body: { id: PRODUCTION, title: 'Калинка', artist: '', language: 'ru', status: 'needs_editing', created_by: 'u1', source_id: null, created_at: '2026-11-25T10:00:00Z', updated_at: '2026-11-25T10:00:00Z' },
      },
      [`GET /v1/productions/${PRODUCTION}/revisions`]: { status: 200, body: { items: [makeRevision({}, false)] } },
      [`GET /v1/revisions/${REV1}`]: { status: 200, body: makeRevision() },
      'GET /v1/soundfonts': SOUNDFONTS,
      [JOBS]: jobs(),
    })
    const router = createMemoryRouter(routes, { initialEntries: [`/productions/${PRODUCTION}/editor`] })
    render(<RouterProvider router={router} />)
    await settle()
    const trigger = screen.getByRole('button', { name: 'Опубликовать…' })
    trigger.focus()
    fireEvent.click(trigger)
    await settle()
    const dialog = screen.getByRole('dialog', { name: 'Публикация пакета' })
    expect(document.activeElement).toBe(dialog)
    fireEvent.keyDown(dialog, { key: 'Escape' })
    await settle()
    expect(screen.queryByRole('dialog', { name: 'Публикация пакета' })).toBeNull()
    expect(document.activeElement).toBe(trigger)
    // And with the Close button.
    fireEvent.click(trigger)
    await settle()
    fireEvent.click(within(screen.getByRole('dialog', { name: 'Публикация пакета' })).getByRole('button', { name: 'Закрыть' }))
    await settle()
    expect(document.activeElement).toBe(trigger)
  })
})
