import { fireEvent, render, screen, within } from '@testing-library/react'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { routes } from '../App'
import { ACCOMPANIMENT_STORAGE_KEY, accompanimentLabels } from '../accompaniment'
import { makeRevision, makeScore, PRODUCTION, REV1, REV2 } from '../editor/testFixtures'
import { stubCanvas } from '../editor/testCanvas'
import type { Score } from '../editor/types'
import { callsTo, json, stubFetch, type RouteReply } from '../test/fetchRoutes'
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
const synthRadio = () => screen.getByRole('radio', { name: accompanimentLabels.synth })
const separatedRadio = () => screen.getByRole('radio', { name: accompanimentLabels.demucs_no_vocals })
const publishButton = () => screen.getByRole('button', { name: 'Отрендерить и опубликовать' })
const chooseSoundFont = () => fireEvent.change(screen.getByLabelText('SoundFont'), { target: { value: SF } })
const chooseSeparated = () => fireEvent.click(separatedRadio())
function confirmAll() {
  chooseSoundFont()
  fireEvent.click(reviewBox())
}
const bodyOf = (call: unknown[]) => JSON.parse(String((call[1] as RequestInit).body))

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'Date'] })
  window.localStorage.clear()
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
  it('warns that a new package of an unpublished production stays hidden', async () => {
    await open({}, { unpublished: true })
    expect(screen.getByRole('note')).toHaveTextContent('снята с публикации')
  })

  it('shows no catalog warning for a listed production', async () => {
    await open()
    expect(screen.queryByText(/снята с публикации/)).toBeNull()
  })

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
    expect(bodyOf(post[0])).toEqual({ accompaniment_mode: 'synth', soundfont_id: SF, reviewed: true, allow_empty_score: false })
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
    expect(bodyOf(callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/render`)[0])).toEqual({ accompaniment_mode: 'synth', soundfont_id: SF, reviewed: true, allow_empty_score: true })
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

describe('PublishDialog accompaniment selection', () => {
  it('requires review for separated publication but no SoundFont', async () => {
    await open()
    chooseSeparated()
    expect(screen.queryByLabelText('SoundFont')).toBeNull()
    expect(reviewBox()).not.toBeChecked()
    expect(publishButton()).toBeDisabled()
    fireEvent.click(reviewBox())
    expect(publishButton()).toBeEnabled()
  })

  it('allows a silent separated score without silence confirmation and posts the exact body', async () => {
    const { fetchMock } = await open({ [RENDER1]: accepted }, { score: silentScore() })
    chooseSeparated()
    expect(silenceBox()).toBeNull()
    fireEvent.click(reviewBox())
    expect(publishButton()).toBeEnabled()
    fireEvent.click(publishButton())
    await settle()
    expect(bodyOf(callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/render`)[0])).toEqual({
      accompaniment_mode: 'demucs_no_vocals',
      reviewed: true,
      allow_empty_score: false,
    })
  })

  it.each([
    ['an empty', { status: 200, body: { items: [] } }],
    ['a failed', { status: 500, body: { code: 'internal_error', message: 'unavailable' } }],
  ])('allows separated publication with %s SoundFont list and no list blocker', async (_label, soundFonts) => {
    await open({ 'GET /v1/soundfonts': soundFonts })
    chooseSeparated()
    expect(screen.queryByLabelText('SoundFont')).toBeNull()
    expect(screen.queryByText('Не удалось загрузить список SoundFont')).toBeNull()
    fireEvent.click(reviewBox())
    expect(publishButton()).toBeEnabled()
  })

  it('preserves the selected SoundFont while separated mode hides it', async () => {
    await open()
    chooseSoundFont()
    chooseSeparated()
    expect(screen.queryByLabelText('SoundFont')).toBeNull()
    fireEvent.click(synthRadio())
    expect(screen.getByLabelText('SoundFont')).toHaveValue(SF)
  })

  it('restores the separated preference without accepting the review', async () => {
    window.localStorage.setItem(ACCOMPANIMENT_STORAGE_KEY, 'demucs_no_vocals')
    await open()
    expect(separatedRadio()).toBeChecked()
    expect(reviewBox()).not.toBeChecked()
    expect(publishButton()).toBeDisabled()
    fireEvent.click(reviewBox())
    expect(publishButton()).toBeEnabled()
  })

  it('persists only explicit synth and separated selections', async () => {
    await open()
    expect(synthRadio()).toBeChecked()
    expect(window.localStorage.getItem(ACCOMPANIMENT_STORAGE_KEY)).toBeNull()
    chooseSeparated()
    expect(window.localStorage.getItem(ACCOMPANIMENT_STORAGE_KEY)).toBe('demucs_no_vocals')
    fireEvent.click(synthRadio())
    expect(window.localStorage.getItem(ACCOMPANIMENT_STORAGE_KEY)).toBe('synth')
  })

  it('uses safe synth for a corrupt stored preference without overwriting it', async () => {
    window.localStorage.setItem(ACCOMPANIMENT_STORAGE_KEY, 'original_with_vocals')
    await open()
    expect(synthRadio()).toBeChecked()
    expect(window.localStorage.getItem(ACCOMPANIMENT_STORAGE_KEY)).toBe('original_with_vocals')
  })

  it('uses safe synth when preference storage is denied', async () => {
    const getItem = vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => { throw new Error('denied') })
    try {
      await open()
      expect(synthRadio()).toBeChecked()
      expect(screen.getByLabelText('SoundFont')).toBeInTheDocument()
    } finally {
      getItem.mockRestore()
    }
  })

  it('does not retry separation_unavailable as a synth render', async () => {
    const { fetchMock } = await open({
      [RENDER1]: { status: 409, body: { code: 'separation_unavailable', message: 'Separated source is unavailable' } },
    })
    chooseSeparated()
    fireEvent.click(reviewBox())
    fireEvent.click(publishButton())
    await settle()
    const posts = callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/render`)
    expect(posts).toHaveLength(1)
    expect(bodyOf(posts[0])).toEqual({ accompaniment_mode: 'demucs_no_vocals', reviewed: true, allow_empty_score: false })
    expect(screen.getByRole('alert')).toHaveTextContent('Separated source is unavailable')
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

  it('ignores a stale mount job lookup after a separated render is accepted', async () => {
    const oldJob = 'aaaaaaaa-0000-4000-8000-000000000001'
    const newJob = 'bbbbbbbb-0000-4000-8000-000000000002'
    const oldPackage = 'cccccccc-0000-4000-8000-000000000003'
    const newPackage = 'dddddddd-0000-4000-8000-000000000004'
    let resolveMount!: (response: Response) => void
    const mountReply = new Promise<Response>((resolve) => { resolveMount = resolve })
    await open({
      [RENDER1]: {
        status: 202,
        body: { job: { ...accepted.body.job, id: newJob }, package: null, created: true, render_config_hash: 'new-hash' },
      },
      [JOBS]: [
        () => mountReply,
        jobs(
          job('succeeded', 100, { id: oldJob, output: { published_package_id: oldPackage } }),
          job('succeeded', 100, { id: newJob, output: { published_package_id: newPackage } }),
        ),
      ],
    })
    chooseSeparated()
    fireEvent.click(reviewBox())
    fireEvent.click(publishButton())
    await settle()

    resolveMount(json(200, { items: [job('leased', 20, { id: oldJob })] }))
    await settle()
    await settle(1000)

    expect(screen.getByRole('link', { name: 'Открыть опубликованный пакет' })).toHaveAttribute('href', `/packages/${newPackage}`)
  })

  it('ignores a stale mount job lookup after an immediate separated package result', async () => {
    const oldJob = 'aaaaaaaa-0000-4000-8000-000000000001'
    const oldPackage = 'cccccccc-0000-4000-8000-000000000003'
    const newPackage = 'dddddddd-0000-4000-8000-000000000004'
    let resolveMount!: (response: Response) => void
    const mountReply = new Promise<Response>((resolve) => { resolveMount = resolve })
    await open({
      [RENDER1]: {
        status: 200,
        body: { job: null, package: pkg({ id: newPackage, render_config_hash: 'new-hash' }), created: false, render_config_hash: 'new-hash' },
      },
      [JOBS]: [() => mountReply, jobs(job('succeeded', 100, { id: oldJob, output: { published_package_id: oldPackage } }))],
    })
    chooseSeparated()
    fireEvent.click(reviewBox())
    fireEvent.click(publishButton())
    await settle()
    expect(screen.getByRole('link', { name: 'Открыть опубликованный пакет' })).toHaveAttribute('href', `/packages/${newPackage}`)

    resolveMount(json(200, { items: [job('leased', 20, { id: oldJob })] }))
    await settle()
    await settle(1000)

    expect(screen.getByRole('link', { name: 'Открыть опубликованный пакет' })).toHaveAttribute('href', `/packages/${newPackage}`)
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

  it('opens only the exact requested configuration when a wrong same-revision package has a higher version', async () => {
    const wrong = 'aaaaaaaa-0000-4000-8000-000000000001'
    await open({
      [RENDER1]: accepted,
      [JOBS]: [jobs(), jobs(job('succeeded', 100, { output: {} }))],
      [`GET /v1/productions/${PRODUCTION}/packages`]: {
        status: 200,
        body: { items: [pkg({ id: wrong, version: 99, render_config_hash: 'other' }), pkg()] },
      },
    })
    confirmAll()
    fireEvent.click(publishButton())
    await settle()
    await settle(1000)
    expect(screen.getByRole('link', { name: 'Открыть опубликованный пакет' })).toHaveAttribute('href', `/packages/${PKG}`)
  })

  it('prefers the succeeded job output hash over the held request hash', async () => {
    const requested = 'aaaaaaaa-0000-4000-8000-000000000001'
    const fromOutput = 'bbbbbbbb-0000-4000-8000-000000000002'
    await open({
      [RENDER1]: {
        status: 202,
        body: { job: { ...accepted.body.job }, package: null, created: true, render_config_hash: 'request-hash' },
      },
      [JOBS]: [jobs(), jobs(job('succeeded', 100, { output: { render_config_hash: 'output-hash' } }))],
      [`GET /v1/productions/${PRODUCTION}/packages`]: {
        status: 200,
        body: {
          items: [
            pkg({ id: requested, version: 99, render_config_hash: 'request-hash' }),
            pkg({ id: fromOutput, render_config_hash: 'output-hash' }),
          ],
        },
      },
    })
    confirmAll()
    fireEvent.click(publishButton())
    await settle()
    await settle(1000)
    expect(screen.getByRole('link', { name: 'Открыть опубликованный пакет' })).toHaveAttribute('href', `/packages/${fromOutput}`)
  })

  it('does not open a newer package with a different configuration or revision', async () => {
    await open({
      [RENDER1]: accepted,
      [JOBS]: [jobs(), jobs(job('succeeded', 100, { output: {} }))],
      [`GET /v1/productions/${PRODUCTION}/packages`]: {
        status: 200,
        body: {
          items: [
            pkg({ id: 'aaaaaaaa-0000-4000-8000-000000000001', version: 99, render_config_hash: 'other' }),
            pkg({ id: 'bbbbbbbb-0000-4000-8000-000000000002', revision_id: REV2, version: 100 }),
          ],
        },
      },
    })
    confirmAll()
    fireEvent.click(publishButton())
    await settle()
    await settle(1000)
    expect(screen.queryByRole('link', { name: 'Открыть опубликованный пакет' })).toBeNull()
    expect(screen.getByRole('alert')).toHaveTextContent('Рендер завершён, но опубликованный пакет не найден')
  })

  it('uses the output render_config_hash when a render is resumed', async () => {
    const wrong = 'aaaaaaaa-0000-4000-8000-000000000001'
    await open({
      [JOBS]: [jobs(job('leased', 40)), jobs(job('succeeded', 100, { output: { render_config_hash: 'h' } }))],
      [`GET /v1/productions/${PRODUCTION}/packages`]: {
        status: 200,
        body: { items: [pkg({ id: wrong, version: 99, render_config_hash: 'other' }), pkg()] },
      },
    })
    expect(screen.getByRole('progressbar', { name: 'Рендер пакета' })).toHaveAttribute('aria-valuenow', '40')
    await settle(1000)
    expect(screen.getByRole('link', { name: 'Открыть опубликованный пакет' })).toHaveAttribute('href', `/packages/${PKG}`)
  })

  it('shows not found without listing packages when neither a package id nor exact hash is available', async () => {
    const { fetchMock } = await open({
      [JOBS]: [jobs(job('leased', 40)), jobs(job('succeeded', 100, { output: {} }))],
    })
    await settle(1000)
    expect(callsTo(fetchMock, 'GET', `/v1/productions/${PRODUCTION}/packages`)).toHaveLength(0)
    expect(screen.queryByRole('link', { name: 'Открыть опубликованный пакет' })).toBeNull()
    expect(screen.getByRole('alert')).toHaveTextContent('Рендер завершён, но опубликованный пакет не найден')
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

  it('keeps accepted B authoritative when A retry resolves later without a published package id', async () => {
    const aJob = 'aaaaaaaa-0000-4000-8000-000000000001'
    const bJob = 'bbbbbbbb-0000-4000-8000-000000000002'
    const aPackage = 'cccccccc-0000-4000-8000-000000000003'
    const bPackage = 'dddddddd-0000-4000-8000-000000000004'
    const packagesPath = `/v1/productions/${PRODUCTION}/packages`
    let resolveRetry!: (response: Response) => void
    const retryReply = new Promise<Response>((resolve) => { resolveRetry = resolve })
    let resolveB!: (response: Response) => void
    const bReply = new Promise<Response>((resolve) => { resolveB = resolve })
    const { fetchMock } = await open({
      [RENDER1]: [
        { status: 202, body: { job: { ...accepted.body.job, id: aJob }, package: null, created: true, render_config_hash: 'a-hash' } },
        () => bReply,
      ],
      [JOBS]: [
        jobs(),
        jobs(job('failed', 20, { id: aJob, error: { code: 'render_failed', message: 'A failed' } })),
        jobs(
          job('succeeded', 100, { id: aJob, output: { render_config_hash: 'a-hash' } }),
          job('leased', 25, { id: bJob }),
        ),
        jobs(job('succeeded', 100, { id: bJob, output: { published_package_id: bPackage } })),
      ],
      [`POST /v1/jobs/${aJob}/retry`]: () => retryReply,
      [`GET ${packagesPath}`]: {
        status: 200,
        body: { items: [pkg({ id: aPackage, render_config_hash: 'a-hash' }), pkg({ id: bPackage, render_config_hash: 'b-hash' })] },
      },
    })
    confirmAll()
    fireEvent.click(publishButton())
    await settle()
    await settle(1000)
    fireEvent.click(screen.getByRole('button', { name: 'Повторить рендер' }))
    chooseSeparated()
    fireEvent.click(publishButton())

    resolveB(json(202, { job: { ...accepted.body.job, id: bJob }, package: null, created: true, render_config_hash: 'b-hash' }))
    await settle()
    resolveRetry(json(200, job('queued', 0, { id: aJob })))
    await settle()
    await settle(1000)

    expect(screen.queryByRole('link', { name: 'Открыть опубликованный пакет' })).toBeNull()
    expect(screen.getByRole('progressbar', { name: 'Рендер пакета' })).toHaveAttribute('aria-valuenow', '25')
    await settle(1000)
    expect(screen.getByRole('link', { name: 'Открыть опубликованный пакет' })).toHaveAttribute('href', `/packages/${bPackage}`)
    expect(callsTo(fetchMock, 'GET', packagesPath)).toHaveLength(0)
  })

  it('keeps an immediate B package when A retry resolves after it', async () => {
    const aJob = 'aaaaaaaa-0000-4000-8000-000000000001'
    const aPackage = 'cccccccc-0000-4000-8000-000000000003'
    const bPackage = 'dddddddd-0000-4000-8000-000000000004'
    let resolveRetry!: (response: Response) => void
    const retryReply = new Promise<Response>((resolve) => { resolveRetry = resolve })
    let resolveB!: (response: Response) => void
    const bReply = new Promise<Response>((resolve) => { resolveB = resolve })
    await open({
      [RENDER1]: [
        { status: 202, body: { job: { ...accepted.body.job, id: aJob }, package: null, created: true, render_config_hash: 'a-hash' } },
        () => bReply,
      ],
      [JOBS]: [
        jobs(),
        jobs(job('failed', 20, { id: aJob, error: { code: 'render_failed', message: 'A failed' } })),
        jobs(job('succeeded', 100, { id: aJob, output: { published_package_id: aPackage } })),
      ],
      [`POST /v1/jobs/${aJob}/retry`]: () => retryReply,
    })
    confirmAll()
    fireEvent.click(publishButton())
    await settle()
    await settle(1000)
    fireEvent.click(screen.getByRole('button', { name: 'Повторить рендер' }))
    chooseSeparated()
    fireEvent.click(publishButton())

    resolveB(json(200, { job: null, package: pkg({ id: bPackage, render_config_hash: 'b-hash' }), created: false, render_config_hash: 'b-hash' }))
    await settle()
    expect(screen.getByRole('link', { name: 'Открыть опубликованный пакет' })).toHaveAttribute('href', `/packages/${bPackage}`)
    resolveRetry(json(200, job('queued', 0, { id: aJob })))
    await settle()
    await settle(1000)

    expect(screen.getByRole('link', { name: 'Открыть опубликованный пакет' })).toHaveAttribute('href', `/packages/${bPackage}`)
  })

  it('keeps pending B authoritative when A retry resolves before its immediate package', async () => {
    const aJob = 'aaaaaaaa-0000-4000-8000-000000000001'
    const aPackage = 'cccccccc-0000-4000-8000-000000000003'
    const bPackage = 'dddddddd-0000-4000-8000-000000000004'
    let resolveRetry!: (response: Response) => void
    const retryReply = new Promise<Response>((resolve) => { resolveRetry = resolve })
    let resolveB!: (response: Response) => void
    const bReply = new Promise<Response>((resolve) => { resolveB = resolve })
    await open({
      [RENDER1]: [
        { status: 202, body: { job: { ...accepted.body.job, id: aJob }, package: null, created: true, render_config_hash: 'a-hash' } },
        () => bReply,
      ],
      [JOBS]: [
        jobs(),
        jobs(job('failed', 20, { id: aJob, error: { code: 'render_failed', message: 'A failed' } })),
        jobs(job('succeeded', 100, { id: aJob, output: { published_package_id: aPackage } })),
      ],
      [`POST /v1/jobs/${aJob}/retry`]: () => retryReply,
    })
    confirmAll()
    fireEvent.click(publishButton())
    await settle()
    await settle(1000)
    fireEvent.click(screen.getByRole('button', { name: 'Повторить рендер' }))
    chooseSeparated()
    fireEvent.click(publishButton())

    resolveRetry(json(200, job('queued', 0, { id: aJob })))
    await settle()
    await settle(1000)
    expect(screen.queryByRole('link', { name: 'Открыть опубликованный пакет' })).toBeNull()

    resolveB(json(200, { job: null, package: pkg({ id: bPackage, render_config_hash: 'b-hash' }), created: false, render_config_hash: 'b-hash' }))
    await settle()
    expect(screen.getByRole('link', { name: 'Открыть опубликованный пакет' })).toHaveAttribute('href', `/packages/${bPackage}`)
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
    const first = synthRadio()
    const closeButton = screen.getByRole('button', { name: 'Закрыть' })
    expect(document.activeElement).toBe(dialog())
    // Shift+Tab from the dialog container wraps to the last control.
    tab(true)
    expect(document.activeElement).toBe(closeButton)
    // Tab from the last control wraps to the first.
    tab()
    expect(document.activeElement).toBe(first)
    tab(true)
    expect(document.activeElement).toBe(closeButton)
  })

  it('skips disabled controls when wrapping', async () => {
    await open()
    // The publish button is disabled until confirmed: Shift+Tab from the
    // first control lands on the last enabled one.
    synthRadio().focus()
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
