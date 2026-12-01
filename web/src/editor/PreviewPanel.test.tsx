import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { settle } from '../test/settle'
import { callsTo, json, stubFetch, type RouteReply } from '../test/fetchRoutes'
import { ACCOMPANIMENT_STORAGE_KEY } from '../accompaniment'
import { createMediaClock, type MediaClock } from './mediaClock'
import { PreviewPanel } from './PreviewPanel'
import { PRODUCTION, REV1 } from './testFixtures'

const SF = '6a7b8c9d-0e1f-4a2b-8c3d-4e5f6a7b8c9d'
const JOB = '9f8e7d6c-5b4a-4392-8170-6f5e4d3c2b1a'
const SOUNDFONTS = { status: 200, body: { items: [{ id: SF, name: 'GeneralUser', version: '2.0', license_text: 'x', sha256: 'a'.repeat(64), size_bytes: 10, created_by: 'u', created_at: '' }] } }
const JOBS = `GET /v1/jobs`
const PREVIEW_URL = `GET /v1/jobs/${JOB}/preview-url`
const SOURCE_URL = `GET /v1/productions/${PRODUCTION}/source-url`

const job = (status: string, progress = 0, extra = {}) => ({
  id: JOB, production_id: PRODUCTION, revision_id: REV1, kind: 'render_preview', status, progress,
  attempts: 1, max_attempts: 3, available_at: '', lease_owner: null, lease_expires_at: null, heartbeat_at: null,
  warnings: null, error: null, output: null, created_at: '', updated_at: '', completed_at: null, ...extra,
})
const jobs = (...items: object[]) => ({ status: 200, body: { items } })

// ---- media element and animation frame fakes ----

const frames = new Map<number, FrameRequestCallback>()
let nextFrame = 1
const media = { time: new WeakMap<HTMLMediaElement, number>(), paused: new WeakMap<HTMLMediaElement, boolean>() }

function fakeMedia() {
  vi.spyOn(HTMLMediaElement.prototype, 'currentTime', 'get').mockImplementation(function (this: HTMLMediaElement) {
    return media.time.get(this) ?? 0
  })
  vi.spyOn(HTMLMediaElement.prototype, 'currentTime', 'set').mockImplementation(function (this: HTMLMediaElement, v: number) {
    media.time.set(this, v)
  })
  vi.spyOn(HTMLMediaElement.prototype, 'paused', 'get').mockImplementation(function (this: HTMLMediaElement) {
    return media.paused.get(this) ?? true
  })
  vi.spyOn(HTMLMediaElement.prototype, 'play').mockImplementation(function (this: HTMLMediaElement) {
    media.paused.set(this, false)
    this.dispatchEvent(new Event('play'))
    return Promise.resolve()
  })
  vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(function (this: HTMLMediaElement) {
    media.paused.set(this, true)
    this.dispatchEvent(new Event('pause'))
  })
  vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => {})
  frames.clear()
  vi.stubGlobal('requestAnimationFrame', (cb: FrameRequestCallback) => {
    const id = nextFrame++
    frames.set(id, cb)
    return id
  })
  vi.stubGlobal('cancelAnimationFrame', (id: number) => {
    frames.delete(id)
  })
}

function runFrame() {
  const pending = [...frames.values()]
  frames.clear()
  act(() => pending.forEach((cb) => cb(0)))
}

const audio = () => document.querySelector('audio') as HTMLAudioElement
const audios = () => document.querySelectorAll('audio, video')
function loaded(el = audio()) {
  act(() => {
    el.dispatchEvent(new Event('loadedmetadata'))
  })
}

let clock: MediaClock
const saveNow = vi.fn(() => Promise.resolve())

function renderPanel(props: Partial<Parameters<typeof PreviewPanel>[0]> = {}) {
  return render(
    <PreviewPanel productionId={PRODUCTION} revisionId={REV1} durationMs={60000} clock={clock} dirty={false} saveNow={saveNow} {...props} />,
  )
}

async function open(routes: Record<string, RouteReply | RouteReply[]> = {}, props = {}) {
  const fetchMock = stubFetch({ 'GET /v1/soundfonts': SOUNDFONTS, ...routes })
  const view = renderPanel(props)
  await settle()
  return { fetchMock, ...view }
}

function setRange(startS: string, endS: string) {
  fireEvent.change(screen.getByLabelText('Начало фрагмента, с'), { target: { value: startS } })
  fireEvent.change(screen.getByLabelText('Конец фрагмента, с'), { target: { value: endS } })
}

const chooseSoundFont = () => fireEvent.change(screen.getByLabelText('SoundFont'), { target: { value: SF } })
const renderButton = () => screen.getByRole('button', { name: 'Отрендерить фрагмент' })

/** Renders 10–25 s in the requested accompaniment mode and lets the job succeed. */
async function rendered(extra: Record<string, RouteReply | RouteReply[]> = {}, requestMode: 'synth' | 'demucs_no_vocals' = 'synth') {
  const env = await open({
    [`POST /v1/revisions/${REV1}/previews`]: { status: 201, body: { job: { id: JOB, status: 'queued', kind: 'render_preview' }, created: true } },
    [JOBS]: [jobs(job('leased', 40)), jobs(job('succeeded', 100))],
    [PREVIEW_URL]: { status: 200, body: { url: 'http://s3/preview.wav?sig=1', expires_at: '' } },
    [SOURCE_URL]: { status: 200, body: { url: 'http://s3/source.mp3?sig=1', expires_at: '' } },
    ...extra,
  })
  if (requestMode === 'synth') chooseSoundFont()
  else fireEvent.click(screen.getByRole('radio', { name: 'Оригинал без вокала' }))
  setRange('10', '25')
  fireEvent.click(renderButton())
  await settle()
  await settle(1000)
  await settle(1000)
  return env
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'Date'] })
  fakeMedia()
  clock = createMediaClock()
  window.localStorage.clear()
  saveNow.mockClear()
})
afterEach(() => {
  vi.useRealTimers()
})

describe('PreviewPanel range and request', () => {
  it('lists SoundFonts and requires one plus a valid range of at most 30 s', async () => {
    await open()
    expect(screen.getByRole('option', { name: /GeneralUser 2\.0/ })).toBeInTheDocument()
    expect(renderButton()).toBeDisabled()
    chooseSoundFont()
    expect(renderButton()).toBeEnabled()
    setRange('10', '40.5')
    expect(screen.getByText('Фрагмент не может быть длиннее 30 с')).toBeInTheDocument()
    expect(renderButton()).toBeDisabled()
    setRange('20', '20')
    expect(screen.getByText('Конец должен быть позже начала')).toBeInTheDocument()
    setRange('50', '61')
    expect(screen.getByText('Конец не может быть позже конца песни (60 с)')).toBeInTheDocument()
    setRange('-1', '5')
    expect(screen.getByText('Начало не может быть меньше 0')).toBeInTheDocument()
    setRange('30', '60')
    expect(renderButton()).toBeEnabled()
  })

  it('saves pending edits, posts the exact request, polls the job and fetches the URL only after success', async () => {
    const { fetchMock } = await rendered()
    expect(saveNow).not.toHaveBeenCalled()
    const post = callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/previews`)
    expect(post).toHaveLength(1)
    expect(JSON.parse(String((post[0][1] as RequestInit).body))).toEqual({ start_ms: 10000, end_ms: 25000, accompaniment_mode: 'synth', soundfont_id: SF })
    const polls = callsTo(fetchMock, 'GET', '/v1/jobs')
    expect(polls).toHaveLength(2)
    expect(String(polls[0][0])).toBe(`/v1/jobs?production_id=${PRODUCTION}`)
    expect(callsTo(fetchMock, 'GET', `/v1/jobs/${JOB}/preview-url`)).toHaveLength(1)
    expect(audio().getAttribute('src')).toBe('http://s3/preview.wav?sig=1')
    expect(screen.getByRole('radio', { name: 'Синтез' })).toBeChecked()
    // No more polling once the job is terminal.
    await settle(5000)
    expect(callsTo(fetchMock, 'GET', '/v1/jobs')).toHaveLength(2)
  })

  it('posts the exact separated request without a SoundFont and polls the same job to its preview URL', async () => {
    const { fetchMock } = await rendered({}, 'demucs_no_vocals')
    const post = callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/previews`)
    expect(post).toHaveLength(1)
    expect(JSON.parse(String((post[0][1] as RequestInit).body))).toEqual({
      start_ms: 10000,
      end_ms: 25000,
      accompaniment_mode: 'demucs_no_vocals',
    })
    expect(callsTo(fetchMock, 'GET', '/v1/jobs')).toHaveLength(2)
    expect(callsTo(fetchMock, 'GET', `/v1/jobs/${JOB}/preview-url`)).toHaveLength(1)
    expect(audio().getAttribute('src')).toBe('http://s3/preview.wav?sig=1')
    expect(screen.getByRole('radio', { name: 'Оригинал без вокала' })).toBeChecked()
  })

  it.each([
    ['an empty SoundFont list', { status: 200, body: { items: [] } }],
    ['a failed SoundFont list', { status: 500, body: { code: 'internal_error', message: 'unavailable' } }],
  ])('renders separated audio with %s and shows no SoundFont blocker', async (_name, soundFonts) => {
    const { fetchMock } = await open({
      'GET /v1/soundfonts': soundFonts,
      [`POST /v1/revisions/${REV1}/previews`]: { status: 201, body: { job: { id: JOB, status: 'queued' }, created: true } },
      [JOBS]: jobs(job('succeeded', 100)),
      [PREVIEW_URL]: { status: 200, body: { url: 'http://s3/separated.wav', expires_at: '' } },
    })
    fireEvent.click(screen.getByRole('radio', { name: 'Оригинал без вокала' }))
    expect(renderButton()).toBeEnabled()
    expect(screen.queryByLabelText('SoundFont')).toBeNull()
    expect(screen.queryByText('Не удалось загрузить список SoundFont')).toBeNull()
    fireEvent.click(renderButton())
    await settle()
    await settle(1000)
    expect(JSON.parse(String((callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/previews`)[0][1] as RequestInit).body))).toEqual({
      start_ms: 0,
      end_ms: 30000,
      accompaniment_mode: 'demucs_no_vocals',
    })
    expect(audio().getAttribute('src')).toBe('http://s3/separated.wav')
  })

  it('shows separation_unavailable without making a fallback synth request', async () => {
    const { fetchMock } = await open({
      [`POST /v1/revisions/${REV1}/previews`]: {
        status: 409,
        body: { code: 'separation_unavailable', message: 'Разделение источника ещё не завершено' },
      },
    })
    fireEvent.click(screen.getByRole('radio', { name: 'Оригинал без вокала' }))
    fireEvent.click(renderButton())
    await settle()
    expect(screen.getByRole('alert')).toHaveTextContent('Разделение источника ещё не завершено')
    const posts = callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/previews`)
    expect(posts).toHaveLength(1)
    expect(JSON.parse(String((posts[0][1] as RequestInit).body)).accompaniment_mode).toBe('demucs_no_vocals')
    expect(callsTo(fetchMock, 'GET', '/v1/jobs')).toHaveLength(0)
  })

  it('shows render progress while the job is active and does not ask for a URL yet', async () => {
    const { fetchMock } = await open({
      [`POST /v1/revisions/${REV1}/previews`]: { status: 201, body: { job: { id: JOB, status: 'queued' }, created: true } },
      [JOBS]: jobs(job('leased', 40)),
    })
    chooseSoundFont()
    fireEvent.click(renderButton())
    await settle()
    await settle(1000)
    expect(screen.getByRole('progressbar', { name: 'Рендер фрагмента' })).toHaveAttribute('aria-valuenow', '40')
    expect(callsTo(fetchMock, 'GET', `/v1/jobs/${JOB}/preview-url`)).toHaveLength(0)
  })

  it('saves unsaved edits before requesting a preview of the saved revision', async () => {
    await open({ [`POST /v1/revisions/${REV1}/previews`]: { status: 201, body: { job: { id: JOB, status: 'queued' }, created: true } }, [JOBS]: jobs(job('queued')) }, { dirty: true })
    chooseSoundFont()
    fireEvent.click(renderButton())
    await settle()
    expect(saveNow).toHaveBeenCalledTimes(1)
  })

  it('does not request a preview when the save fails', async () => {
    saveNow.mockImplementationOnce(() => Promise.reject(new Error('invalid')))
    const { fetchMock } = await open({}, { dirty: true })
    chooseSoundFont()
    fireEvent.click(renderButton())
    await settle()
    expect(callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/previews`)).toHaveLength(0)
    expect(screen.getByRole('alert')).toHaveTextContent('Сначала сохраните изменения')
  })

  it.each([
    ['failed', job('failed', 10, { error: { code: 'render_failed', message: 'FluidSynth crashed' } }), /Рендер не удался: FluidSynth crashed/],
    ['cancelled', job('cancelled'), /Рендер отменён/],
  ])('shows a %s job and offers to retry', async (_name, terminal, text) => {
    const { fetchMock } = await open({
      [`POST /v1/revisions/${REV1}/previews`]: { status: 201, body: { job: { id: JOB, status: 'queued' }, created: true } },
      [JOBS]: jobs(terminal),
    })
    chooseSoundFont()
    fireEvent.click(renderButton())
    await settle()
    await settle(1000)
    expect(screen.getByRole('alert')).toHaveTextContent(text)
    expect(callsTo(fetchMock, 'GET', `/v1/jobs/${JOB}/preview-url`)).toHaveLength(0)
    fireEvent.click(screen.getByRole('button', { name: 'Отрендерить заново' }))
    await settle()
    expect(callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/previews`)).toHaveLength(2)
  })

  it('reports offline while polling and resumes', async () => {
    await open({
      [`POST /v1/revisions/${REV1}/previews`]: { status: 201, body: { job: { id: JOB, status: 'queued' }, created: true } },
      [JOBS]: [() => Promise.reject(new TypeError('Failed to fetch')), jobs(job('leased', 70))],
    })
    chooseSoundFont()
    fireEvent.click(renderButton())
    await settle()
    await settle(1000)
    expect(screen.getByText(/Нет связи/)).toBeInTheDocument()
    await settle(1000)
    expect(screen.getByRole('progressbar', { name: 'Рендер фрагмента' })).toHaveAttribute('aria-valuenow', '70')
  })

  it('stops polling on unmount', async () => {
    const { fetchMock, unmount } = await open({
      [`POST /v1/revisions/${REV1}/previews`]: { status: 201, body: { job: { id: JOB, status: 'queued' }, created: true } },
      [JOBS]: jobs(job('queued')),
    })
    chooseSoundFont()
    fireEvent.click(renderButton())
    await settle()
    await settle(1000)
    const before = callsTo(fetchMock, 'GET', '/v1/jobs').length
    unmount()
    await settle(5000)
    expect(callsTo(fetchMock, 'GET', '/v1/jobs')).toHaveLength(before)
  })
})

describe('PreviewPanel accompaniment preference', () => {
  it('initially selects synth when no preference is stored', async () => {
    await open()
    expect(screen.getByRole('radio', { name: 'Синтез' })).toBeChecked()
    expect(screen.getByLabelText('SoundFont')).toBeInTheDocument()
  })

  it('restores separated selection without requiring a SoundFont', async () => {
    window.localStorage.setItem(ACCOMPANIMENT_STORAGE_KEY, 'demucs_no_vocals')
    await open({ 'GET /v1/soundfonts': { status: 200, body: { items: [] } } })
    expect(screen.getByRole('radio', { name: 'Оригинал без вокала' })).toBeChecked()
    expect(screen.queryByLabelText('SoundFont')).toBeNull()
    expect(renderButton()).toBeEnabled()
  })

  it.each(['corrupt', 'denied'])('does not block playback selection when preference storage is %s', async (kind) => {
    if (kind === 'corrupt') window.localStorage.setItem(ACCOMPANIMENT_STORAGE_KEY, 'original')
    else {
      vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
        throw new DOMException('denied', 'SecurityError')
      })
    }
    await open()
    expect(screen.getByRole('radio', { name: 'Синтез' })).toBeChecked()
    chooseSoundFont()
    expect(renderButton()).toBeEnabled()
  })

  it('keeps the saved accompaniment when original is selected and renders that accompaniment', async () => {
    window.localStorage.setItem(ACCOMPANIMENT_STORAGE_KEY, 'demucs_no_vocals')
    const { fetchMock } = await open({
      [`POST /v1/revisions/${REV1}/previews`]: { status: 201, body: { job: { id: JOB, status: 'queued' }, created: true } },
      [JOBS]: jobs(job('queued')),
      [SOURCE_URL]: { status: 200, body: { url: 'http://s3/source.mp3?sig=1', expires_at: '' } },
    })
    const write = vi.spyOn(Storage.prototype, 'setItem')
    fireEvent.click(screen.getByRole('radio', { name: 'Оригинал с вокалом' }))
    await settle()
    expect(write).not.toHaveBeenCalled()
    expect(window.localStorage.getItem(ACCOMPANIMENT_STORAGE_KEY)).toBe('demucs_no_vocals')
    fireEvent.click(renderButton())
    await settle()
    expect(JSON.parse(String((callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/previews`)[0][1] as RequestInit).body))).toEqual({
      start_ms: 0,
      end_ms: 30000,
      accompaniment_mode: 'demucs_no_vocals',
    })
    expect(write).not.toHaveBeenCalled()
  })
})

describe('PreviewPanel synchronized playback', () => {
  it('loads a late result with its request mode but keeps the newer selection for the next render', async () => {
    const { fetchMock } = await open({
      [`POST /v1/revisions/${REV1}/previews`]: { status: 201, body: { job: { id: JOB, status: 'queued' }, created: true } },
      [JOBS]: [jobs(job('leased', 40)), jobs(job('succeeded', 100))],
      [PREVIEW_URL]: { status: 200, body: { url: 'http://s3/separated-late.wav', expires_at: '' } },
    })
    fireEvent.click(screen.getByRole('radio', { name: 'Оригинал без вокала' }))
    fireEvent.click(renderButton())
    await settle()
    await settle(1000)
    fireEvent.click(screen.getByRole('radio', { name: 'Синтез' }))
    expect(screen.getByRole('radio', { name: 'Синтез' })).toBeChecked()
    await settle(1000)
    expect(callsTo(fetchMock, 'GET', `/v1/jobs/${JOB}/preview-url`)).toHaveLength(1)
    expect(screen.getByRole('radio', { name: 'Оригинал без вокала' })).toBeChecked()
    expect(audio().getAttribute('src')).toBe('http://s3/separated-late.wav')
    loaded(audio())
    fireEvent.change(screen.getByLabelText('Позиция во фрагменте, мс'), { target: { value: '1000' } })
    expect(audio().currentTime).toBe(1)
    expect(window.localStorage.getItem(ACCOMPANIMENT_STORAGE_KEY)).toBe('synth')

    chooseSoundFont()
    fireEvent.click(renderButton())
    await settle()
    const posts = callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/previews`)
    expect(posts).toHaveLength(2)
    expect(JSON.parse(String((posts[1][1] as RequestInit).body))).toEqual({
      start_ms: 0,
      end_ms: 30000,
      accompaniment_mode: 'synth',
      soundfont_id: SF,
    })
    expect(window.localStorage.getItem(ACCOMPANIMENT_STORAGE_KEY)).toBe('synth')
  })

  it('never reuses a separated URL for unrendered synth selection and resets the native resource', async () => {
    const { fetchMock } = await rendered({}, 'demucs_no_vocals')
    const loadMedia = vi.mocked(HTMLMediaElement.prototype.load)
    loadMedia.mockClear()
    loadMedia.mockImplementation(function (this: HTMLMediaElement) {
      media.time.set(this, 0)
      media.paused.set(this, true)
    })
    const el = audio()
    loaded(el)
    el.currentTime = 5
    await act(async () => {
      await el.play()
    })
    expect(el.getAttribute('src')).toBe('http://s3/preview.wav?sig=1')
    fireEvent.click(screen.getByRole('radio', { name: 'Синтез' }))
    await settle()
    expect(screen.getByRole('radio', { name: 'Синтез' })).toBeChecked()
    expect(el.getAttribute('src')).toBeNull()
    expect(loadMedia).toHaveBeenCalledTimes(1)
    expect(el.currentTime).toBe(0)
    expect(el.paused).toBe(true)
    expect(clock.now()).toBeNull()
    expect(screen.queryByLabelText('Позиция во фрагменте, мс')).toBeNull()
    fireEvent.click(screen.getByRole('radio', { name: 'Оригинал без вокала' }))
    await settle()
    expect(el.getAttribute('src')).toBe('http://s3/preview.wav?sig=1')
    expect(callsTo(fetchMock, 'GET', `/v1/jobs/${JOB}/preview-url`)).toHaveLength(1)
  })

  it('unloads the previous mode when accompaniment changes with an invalid start=end range', async () => {
    await rendered({}, 'demucs_no_vocals')
    const el = audio()
    loaded(el)
    el.currentTime = 4
    setRange('10', '10')
    expect(screen.getByText('Конец должен быть позже начала')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('radio', { name: 'Синтез' }))
    await settle()
    expect(screen.getByRole('radio', { name: 'Синтез' })).toBeChecked()
    expect(window.localStorage.getItem(ACCOMPANIMENT_STORAGE_KEY)).toBe('synth')
    expect(el.getAttribute('src')).toBeNull()
    expect(screen.queryByLabelText('Позиция во фрагменте, мс')).toBeNull()
    expect(clock.now()).toBeNull()
    expect(renderButton()).toBeDisabled()
  })

  it('uses one media element and maps relative time when switching synth and original', async () => {
    const { fetchMock } = await rendered()
    expect(audios()).toHaveLength(1)
    const el = audio()
    loaded(el)
    el.currentTime = 5 // 5 s into the synthesized range
    await act(async () => {
      await el.play()
    })
    fireEvent.click(screen.getByRole('radio', { name: 'Оригинал с вокалом' }))
    await settle()
    expect(callsTo(fetchMock, 'GET', `/v1/productions/${PRODUCTION}/source-url`)).toHaveLength(1)
    expect(audios()).toHaveLength(1)
    expect(audio()).toBe(el)
    expect(el.getAttribute('src')).toBe('http://s3/source.mp3?sig=1')
    loaded(el)
    expect(el.currentTime).toBe(15) // range start 10 s + 5 s
    expect(el.paused).toBe(false)
    el.currentTime = 17.5
    fireEvent.click(screen.getByRole('radio', { name: 'Синтез' }))
    await settle()
    loaded(el)
    expect(el.getAttribute('src')).toBe('http://s3/preview.wav?sig=1')
    expect(el.currentTime).toBe(7.5)
    expect(el.paused).toBe(false)
  })

  it('a slower Original URL that resolves after a newer Synth choice is ignored', async () => {
    let release: (r: Response) => void = () => {}
    const slow = new Promise<Response>((r) => (release = r))
    const { fetchMock } = await rendered({ [SOURCE_URL]: () => slow })
    const el = audio()
    loaded(el)
    el.currentTime = 4
    await act(async () => {
      await el.play()
    })
    fireEvent.click(screen.getByRole('radio', { name: 'Оригинал с вокалом' })) // waits for the source URL
    await settle()
    fireEvent.click(screen.getByRole('radio', { name: 'Синтез' })) // newer choice, URL already known
    await settle()
    expect(screen.getByRole('radio', { name: 'Синтез' })).toBeChecked()
    // The old request now answers (even with a 401): it must change nothing.
    release(new Response(JSON.stringify({ code: 'unauthenticated', message: 'x' }), { status: 401, headers: { 'Content-Type': 'application/json' } }))
    await settle()
    expect(callsTo(fetchMock, 'GET', `/v1/productions/${PRODUCTION}/source-url`)).toHaveLength(1)
    expect(el.getAttribute('src')).toBe('http://s3/preview.wav?sig=1')
    expect(screen.getByRole('radio', { name: 'Синтез' })).toBeChecked()
    expect(screen.queryByRole('alert')).toBeNull()
    loaded(el)
    expect(el.currentTime).toBe(4) // position kept across the abandoned switch
    expect(el.paused).toBe(false) // and the play state
  })

  it('a slower Original URL that resolves successfully after a newer Synth choice does not switch back', async () => {
    let release: (r: Response) => void = () => {}
    const slow = new Promise<Response>((r) => (release = r))
    await rendered({ [SOURCE_URL]: () => slow })
    const el = audio()
    loaded(el)
    fireEvent.click(screen.getByRole('radio', { name: 'Оригинал с вокалом' }))
    await settle()
    fireEvent.click(screen.getByRole('radio', { name: 'Синтез' }))
    await settle()
    release(new Response(JSON.stringify({ url: 'http://s3/source.mp3?sig=1', expires_at: '' }), { status: 200, headers: { 'Content-Type': 'application/json' } }))
    await settle()
    expect(el.getAttribute('src')).toBe('http://s3/preview.wav?sig=1')
    expect(screen.getByRole('radio', { name: 'Синтез' })).toBeChecked()
  })

  it('seeks within the range through the position slider in both modes', async () => {
    await rendered()
    const el = audio()
    loaded(el)
    fireEvent.change(screen.getByLabelText('Позиция во фрагменте, мс'), { target: { value: '4000' } })
    expect(el.currentTime).toBe(4)
    expect(clock.now()).toBe(14000)
    fireEvent.click(screen.getByRole('radio', { name: 'Оригинал с вокалом' }))
    await settle()
    loaded(el)
    expect(el.currentTime).toBe(14)
    fireEvent.change(screen.getByLabelText('Позиция во фрагменте, мс'), { target: { value: '1000' } })
    expect(el.currentTime).toBe(11)
    expect(clock.now()).toBe(11000)
  })

  it.each(['synth', 'demucs_no_vocals'] as const)('uses clip-relative clock, seek and range end for %s', async (requestMode) => {
    await rendered({}, requestMode)
    const el = audio()
    loaded(el)
    el.currentTime = 4
    await act(async () => {
      await el.play()
    })
    runFrame()
    expect(clock.now()).toBe(14000)
    fireEvent.change(screen.getByLabelText('Позиция во фрагменте, мс'), { target: { value: '1000' } })
    expect(el.currentTime).toBe(1)
    expect(clock.now()).toBe(11000)
    el.currentTime = 15.2
    runFrame()
    expect(el.currentTime).toBe(15)
    expect(el.paused).toBe(true)
    expect(clock.now()).toBe(25000)
  })

  it('drives the shared clock from media currentTime on animation frames only while playing', async () => {
    await rendered()
    const el = audio()
    loaded(el)
    const setInterval = vi.spyOn(window, 'setInterval')
    await act(async () => {
      await el.play()
    })
    el.currentTime = 2.25
    runFrame()
    expect(clock.now()).toBe(12250)
    el.currentTime = 2.5
    runFrame()
    expect(clock.now()).toBe(12500)
    act(() => el.pause())
    expect(frames.size).toBe(0)
    // Advancing timers alone never moves the clock.
    await settle(3000)
    expect(clock.now()).toBe(12500)
    expect(setInterval).not.toHaveBeenCalled()
  })

  it('stops original playback at the end of the range', async () => {
    await rendered()
    const el = audio()
    fireEvent.click(screen.getByRole('radio', { name: 'Оригинал с вокалом' }))
    await settle()
    loaded(el)
    await act(async () => {
      await el.play()
    })
    el.currentTime = 25.2
    runFrame()
    expect(el.paused).toBe(true)
    expect(clock.now()).toBe(25000)
  })

  it('pauses when the document becomes hidden', async () => {
    await rendered()
    const el = audio()
    loaded(el)
    await act(async () => {
      await el.play()
    })
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(true)
    act(() => {
      document.dispatchEvent(new Event('visibilitychange'))
    })
    expect(el.paused).toBe(true)
  })

  it('previews the original before any render, using the selected range', async () => {
    await open({ [SOURCE_URL]: { status: 200, body: { url: 'http://s3/source.mp3?sig=1', expires_at: '' } } })
    expect(screen.getByRole('radio', { name: 'Синтез' })).toBeChecked()
    expect(renderButton()).toBeDisabled()
    setRange('5', '20')
    fireEvent.click(screen.getByRole('radio', { name: 'Оригинал с вокалом' }))
    await settle()
    const el = audio()
    loaded(el)
    expect(el.currentTime).toBe(5)
  })

  it('explains a production without a source', async () => {
    await open({ [SOURCE_URL]: { status: 404, body: { code: 'source_not_found', message: 'Production has no source' } } })
    fireEvent.click(screen.getByRole('radio', { name: 'Оригинал с вокалом' }))
    await settle()
    expect(screen.getByRole('alert')).toHaveTextContent('У постановки нет исходного файла')
  })

  it('refreshes an expired media URL and restores the position', async () => {
    const { fetchMock } = await rendered({
      [PREVIEW_URL]: [{ status: 200, body: { url: 'http://s3/preview.wav?sig=1', expires_at: '' } }, { status: 200, body: { url: 'http://s3/preview.wav?sig=2', expires_at: '' } }],
    })
    const el = audio()
    loaded(el)
    el.currentTime = 3
    act(() => {
      el.dispatchEvent(new Event('error'))
    })
    expect(screen.getByRole('alert')).toHaveTextContent(/ссылка могла истечь/)
    fireEvent.click(screen.getByRole('button', { name: 'Обновить ссылку' }))
    await settle()
    expect(callsTo(fetchMock, 'GET', `/v1/jobs/${JOB}/preview-url`)).toHaveLength(2)
    expect(el.getAttribute('src')).toBe('http://s3/preview.wav?sig=2')
    loaded(el)
    expect(el.currentTime).toBe(3)
  })

  it('refreshes a separated preview from its own job and restores the clip-relative position', async () => {
    const { fetchMock } = await rendered({
      [PREVIEW_URL]: [
        { status: 200, body: { url: 'http://s3/separated.wav?sig=1', expires_at: '' } },
        { status: 200, body: { url: 'http://s3/separated.wav?sig=2', expires_at: '' } },
      ],
    }, 'demucs_no_vocals')
    const el = audio()
    loaded(el)
    el.currentTime = 6
    act(() => {
      el.dispatchEvent(new Event('error'))
    })
    fireEvent.click(screen.getByRole('button', { name: 'Обновить ссылку' }))
    await settle()
    expect(callsTo(fetchMock, 'GET', `/v1/jobs/${JOB}/preview-url`)).toHaveLength(2)
    expect(callsTo(fetchMock, 'GET', `/v1/productions/${PRODUCTION}/source-url`)).toHaveLength(0)
    expect(el.getAttribute('src')).toBe('http://s3/separated.wav?sig=2')
    loaded(el)
    expect(el.currentTime).toBe(6)
    expect(clock.now()).toBe(16000)
  })

  it('clears the shared clock and pauses on unmount', async () => {
    const { unmount } = await rendered()
    const el = audio()
    loaded(el)
    fireEvent.change(screen.getByLabelText('Позиция во фрагменте, мс'), { target: { value: '1000' } })
    expect(clock.now()).toBe(11000)
    unmount()
    expect(clock.now()).toBeNull()
  })
})

describe('PreviewPanel failures', () => {
  it('expires the session state visibly when the preview request is unauthorized', async () => {
    await open({ [`POST /v1/revisions/${REV1}/previews`]: () => json(401, { code: 'unauthorized', message: 'x' }) })
    chooseSoundFont()
    fireEvent.click(renderButton())
    await settle()
    expect(screen.getByRole('alert')).toHaveTextContent('Сессия истекла')
  })

  it('shows a SoundFont list error', async () => {
    stubFetch({ 'GET /v1/soundfonts': { status: 500, body: { code: 'internal_error', message: 'x' } } })
    renderPanel()
    await settle()
    expect(screen.getByText('Не удалось загрузить список SoundFont')).toBeInTheDocument()
  })
})
