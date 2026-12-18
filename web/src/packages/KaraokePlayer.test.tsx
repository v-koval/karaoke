import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { routes } from '../App'
import { callsTo, stubFetch, type RouteReply } from '../test/fetchRoutes'
import { settle } from '../test/settle'
import { findActiveLine, findActiveWord, KaraokePlayer, parseWords } from './KaraokePlayer'
import { KaraokePlayerCore, type KaraokePlayerCoreProps } from './KaraokePlayerCore'
import { stubCanvas } from '../editor/testCanvas'
import type { Lyrics } from '../editor/types'
import type { Package } from '../api/packages'

const PKG = '7c6b5a49-3827-4615-8a4b-3c2d1e0f9a8b'
const PRODUCTION = '5b7d0a52-0c2e-4c8f-9d3a-1f2e3d4c5b6a'
const REV = '0e1d2c3b-4a59-4687-9a8b-7c6d5e4f3a21'
const WORDS = `GET /v1/packages/${PKG}/files/lyrics/words.json`
// The player resolves the short-lived signed URL through the authenticated
// JSON route and gives the video element only that URL (media requests may
// be sent without cookies).
const VIDEO_URL = `GET /v1/packages/${PKG}/file-url/video/final.mp4`
const VIDEO_SRC = 'http://storage.example/karaoke/packages/p/final.mp4?X-Amz-Signature=one'
const VIDEO_SRC_2 = 'http://storage.example/karaoke/packages/p/final.mp4?X-Amz-Signature=two'
// Every test runs at this fixed clock (outer beforeEach), so expiry-dependent
// behaviour never depends on the wall clock.
const BASE = new Date('2026-11-26T10:00:00Z').getTime()
const signed = (url: string) => ({ status: 200, body: { url, expires_at: new Date(BASE + 10 * 60_000).toISOString() } })

const LYRICS: Lyrics = {
  schema_version: 1,
  duration_ms: 5000,
  language: 'ru',
  lines: [
    {
      id: '219f3c3b-99b0-4970-a1ed-315f1630bb6b', text: 'Раз два три', start_ms: 0, end_ms: 2000, confidence: 1,
      words: [
        { text: 'Раз', start_ms: 0, end_ms: 500, confidence: 1 },
        { text: 'два', start_ms: 600, end_ms: 1200, confidence: 1 },
        { text: 'три', start_ms: 1300, end_ms: 2000, confidence: 1 },
      ],
    },
    {
      id: '319f3c3b-99b0-4970-a1ed-315f1630bb6c', text: '<b>четыре</b> пять', start_ms: 2500, end_ms: 4500, confidence: 1,
      words: [
        { text: '<b>четыре</b>', start_ms: 2500, end_ms: 3500, confidence: 1 },
        { text: 'пять', start_ms: 3600, end_ms: 4500, confidence: 1 },
      ],
    },
  ],
}

// ---- media element, animation frame and fullscreen fakes ----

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

const video = () => document.querySelector('video') as HTMLVideoElement
const activeWord = () => document.querySelector('[data-word][data-state="active"]')?.textContent ?? null
const activeLine = () => document.querySelector('[data-line][data-state="active"]')
const captions = () => screen.getByRole('region', { name: 'Субтитры' })

function at(seconds: number, event: 'seeked' | 'timeupdate' | null = 'seeked') {
  act(() => {
    video().currentTime = seconds
    if (event) video().dispatchEvent(new Event(event))
  })
}

async function open(routes: Record<string, RouteReply | RouteReply[]> = {}) {
  const fetchMock = stubFetch({ [WORDS]: { status: 200, body: LYRICS }, [VIDEO_URL]: signed(VIDEO_SRC), ...routes })
  const view = render(<KaraokePlayer packageId={PKG} />)
  await settle()
  return { fetchMock, ...view }
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'Date'] })
  vi.setSystemTime(BASE)
  fakeMedia()
})
afterEach(() => {
  vi.useRealTimers()
  Object.defineProperty(document, 'hidden', { configurable: true, value: false })
})

describe('timing helpers', () => {
  it('binary-searches the active line and finds the word by its line timings', () => {
    const lines = LYRICS.lines
    expect(findActiveLine(lines, 0)).toBe(0)
    expect(findActiveLine(lines, 1999)).toBe(0)
    expect(findActiveLine(lines, 2000)).toBe(-1)
    expect(findActiveLine(lines, 2600)).toBe(1)
    expect(findActiveLine(lines, 4500)).toBe(-1)
    expect(findActiveLine([], 100)).toBe(-1)
    expect(findActiveWord(lines[0], 650)).toBe(1)
    expect(findActiveWord(lines[0], 550)).toBe(-1)
    expect(findActiveWord(lines[0], 1999)).toBe(2)
  })

  it('accepts only lyrics documents of the words.json contract', () => {
    expect(parseWords(LYRICS)).toEqual(LYRICS)
    expect(parseWords({ lines: 'x' })).toBeNull()
    expect(parseWords({ ...LYRICS, lines: [{ ...LYRICS.lines[0], words: [{ text: 1 }] }] })).toBeNull()
    expect(parseWords(null)).toBeNull()
  })
})

describe('KaraokePlayer', () => {
  it('plays final.mp4 in one inline video with native controls and fetches words.json from the package', async () => {
    const { fetchMock } = await open()
    const videos = document.querySelectorAll('video, audio')
    expect(videos).toHaveLength(1)
    expect(video().getAttribute('src')).toBe(VIDEO_SRC)
    expect(video()).toHaveAttribute('controls')
    expect(video()).toHaveAttribute('playsinline')
    expect(callsTo(fetchMock, 'GET', `/v1/packages/${PKG}/files/lyrics/words.json`)).toHaveLength(1)
    for (const [url] of fetchMock.mock.calls) expect(String(url)).not.toContain('/source-url')
    expect(within(captions()).getByText('Раз')).toBeInTheDocument()
  })

  it('renders lyric text as text, never as HTML', async () => {
    await open()
    at(2.6)
    expect(activeWord()).toBe('<b>четыре</b>')
    expect(captions().querySelector('b')).toBeNull()
  })

  it('highlights the active line and word from video.currentTime on animation frames while playing', async () => {
    await open()
    expect(frames.size).toBe(0)
    await act(async () => {
      await video().play()
    })
    expect(frames.size).toBe(1)
    act(() => {
      video().currentTime = 0.1
    })
    runFrame()
    expect(activeLine()).toHaveTextContent('Раз два три')
    expect(activeWord()).toBe('Раз')
    act(() => {
      video().currentTime = 0.7
    })
    runFrame()
    expect(activeWord()).toBe('два')
    expect(document.querySelector('[data-word][data-state="sung"]')).toHaveTextContent('Раз')
    // The loop keeps going only while playing.
    expect(frames.size).toBe(1)
    act(() => video().pause())
    expect(frames.size).toBe(0)
  })

  it('keeps the highlight synchronized on seeks while paused, without a caption clock', async () => {
    await open()
    at(3.7)
    expect(activeLine()).toHaveTextContent('пять')
    expect(activeWord()).toBe('пять')
    at(0.65)
    expect(activeWord()).toBe('два')
    at(1.5, 'timeupdate')
    expect(activeWord()).toBe('три')
    expect(frames.size).toBe(0)
    // No timer of its own: time passing without media events changes nothing.
    act(() => {
      video().currentTime = 3
    })
    await settle(2000)
    expect(activeWord()).toBe('три')
  })

  it('shows the upcoming line between lines without highlighting a word', async () => {
    await open()
    at(2.2)
    expect(activeLine()).toBeNull()
    expect(activeWord()).toBeNull()
    expect(captions()).toHaveTextContent('пять')
  })

  it('cancels the animation frame loop on unmount', async () => {
    const { unmount } = await open()
    await act(async () => {
      await video().play()
    })
    expect(frames.size).toBe(1)
    unmount()
    expect(frames.size).toBe(0)
  })

  it('pauses when the page becomes hidden', async () => {
    await open()
    await act(async () => {
      await video().play()
    })
    Object.defineProperty(document, 'hidden', { configurable: true, value: true })
    act(() => {
      document.dispatchEvent(new Event('visibilitychange'))
    })
    expect(video().paused).toBe(true)
    expect(frames.size).toBe(0)
  })

  it('has an accessible play/pause button driving the same video', async () => {
    await open()
    const button = screen.getByRole('button', { name: 'Воспроизвести' })
    fireEvent.click(button)
    expect(video().paused).toBe(false)
    expect(screen.getByRole('button', { name: 'Пауза' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Пауза' }))
    expect(video().paused).toBe(true)
    expect(screen.getByRole('button', { name: 'Воспроизвести' })).toBeInTheDocument()
  })

  it('changes caption size and high contrast', async () => {
    await open()
    const player = screen.getByTestId('karaoke-player')
    expect(captions()).toHaveAttribute('data-size', 'medium')
    fireEvent.change(screen.getByLabelText('Размер субтитров'), { target: { value: 'xlarge' } })
    expect(captions()).toHaveAttribute('data-size', 'xlarge')
    expect(player).not.toHaveAttribute('data-contrast', 'high')
    fireEvent.click(screen.getByRole('checkbox', { name: 'Высокий контраст' }))
    expect(player).toHaveAttribute('data-contrast', 'high')
  })

  it('enters fullscreen on the player so the captions stay visible', async () => {
    Object.defineProperty(document, 'fullscreenEnabled', { configurable: true, value: true })
    const request = vi.fn(() => Promise.resolve())
    Object.defineProperty(HTMLElement.prototype, 'requestFullscreen', { configurable: true, value: request })
    try {
      await open()
      fireEvent.click(screen.getByRole('button', { name: 'Во весь экран' }))
      expect(request).toHaveBeenCalledTimes(1)
      expect(request.mock.contexts[0]).toBe(screen.getByTestId('karaoke-player'))
    } finally {
      delete (HTMLElement.prototype as { requestFullscreen?: unknown }).requestFullscreen
      Object.defineProperty(document, 'fullscreenEnabled', { configurable: true, value: false })
    }
  })

  it('explains when fullscreen is unavailable', async () => {
    Object.defineProperty(document, 'fullscreenEnabled', { configurable: true, value: false })
    await open()
    expect(screen.getByRole('button', { name: 'Во весь экран' })).toBeDisabled()
    expect(screen.getByText(/Полноэкранный режим недоступен/)).toBeInTheDocument()
  })

  it('reports invalid lyrics but keeps the video playable', async () => {
    await open({ [WORDS]: { status: 200, body: { schema_version: 1, lines: 'nope' } } })
    expect(screen.getByRole('alert')).toHaveTextContent('Файл субтитров повреждён')
    expect(video().getAttribute('src')).toBe(VIDEO_SRC)
  })

  it('reports a lyrics loading error and retries', async () => {
    const { fetchMock } = await open({ [WORDS]: [{ status: 500, body: { code: 'internal_error', message: 'x' } }, { status: 200, body: LYRICS }] })
    expect(screen.getByRole('alert')).toHaveTextContent('Не удалось загрузить субтитры')
    fireEvent.click(screen.getByRole('button', { name: 'Загрузить субтитры снова' }))
    await settle()
    expect(callsTo(fetchMock, 'GET', `/v1/packages/${PKG}/files/lyrics/words.json`)).toHaveLength(2)
    expect(within(captions()).getByText('Раз')).toBeInTheDocument()
  })

  it('never points the video at the cookie-authenticated API route', async () => {
    const { fetchMock } = await open()
    expect(video().getAttribute('src')).not.toContain('/v1/')
    expect(callsTo(fetchMock, 'GET', `/v1/packages/${PKG}/file-url/video/final.mp4`)).toHaveLength(1)
  })

  it('reports a failed signed-URL request and retries it', async () => {
    const { fetchMock } = await open({ [VIDEO_URL]: [{ status: 500, body: { code: 'internal_error', message: 'x' } }, signed(VIDEO_SRC)] })
    expect(video().getAttribute('src')).toBeNull()
    expect(screen.getByRole('alert')).toHaveTextContent('Не удалось загрузить видео')
    fireEvent.click(screen.getByRole('button', { name: 'Перезагрузить видео' }))
    await settle()
    expect(video().getAttribute('src')).toBe(VIDEO_SRC)
    expect(callsTo(fetchMock, 'GET', `/v1/packages/${PKG}/file-url/video/final.mp4`)).toHaveLength(2)
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('expires the session when the signed-URL request answers 401', async () => {
    const expire = vi.fn()
    const auth = await import('../auth/AuthProvider')
    const spy = vi.spyOn(auth, 'useOptionalAuth').mockReturnValue({ expire } as unknown as ReturnType<typeof auth.useOptionalAuth>)
    await open({ [VIDEO_URL]: { status: 401, body: { code: 'unauthenticated', message: 'x' } } })
    expect(expire).toHaveBeenCalled()
    spy.mockRestore()
  })

  it('offers to reload the video after a media error and resumes at the same position', async () => {
    const { fetchMock } = await open({ [VIDEO_URL]: [signed(VIDEO_SRC), signed(VIDEO_SRC_2)] })
    at(3.7)
    act(() => {
      video().dispatchEvent(new Event('error'))
    })
    expect(screen.getByRole('alert')).toHaveTextContent('Не удалось загрузить видео')
    fireEvent.click(screen.getByRole('button', { name: 'Перезагрузить видео' }))
    await settle()
    // an expired link is replaced by a freshly signed one
    expect(video().getAttribute('src')).toBe(VIDEO_SRC_2)
    expect(callsTo(fetchMock, 'GET', `/v1/packages/${PKG}/file-url/video/final.mp4`)).toHaveLength(2)
    act(() => {
      video().currentTime = 0
      video().dispatchEvent(new Event('loadedmetadata'))
    })
    expect(video().currentTime).toBeCloseTo(3.7)
    expect(screen.queryByRole('alert')).toBeNull()
  })
})

describe('signed video URL expiry', () => {
  // The signed storage URL lives ten minutes while a package may run twenty:
  // the player re-resolves it before it expires (and once after an expiry
  // error), keeping the position and the play/pause state.
  const T0 = new Date('2026-11-26T10:00:00Z').getTime()
  const OLD = 'http://storage.example/final.mp4?X-Amz-Signature=old'
  const NEW = 'http://storage.example/final.mp4?X-Amz-Signature=new'
  const at10min = (url: string, from = T0) => ({ status: 200, body: { url, expires_at: new Date(from + 10 * 60_000).toISOString() } })
  const urlCalls = (m: ReturnType<typeof stubFetch>) => callsTo(m, 'GET', `/v1/packages/${PKG}/file-url/video/final.mp4`).length

  beforeEach(() => vi.setSystemTime(T0))

  it('refreshes before expiry while playing and resumes playback at the same position on the new URL', async () => {
    const { fetchMock } = await open({ [VIDEO_URL]: [at10min(OLD), at10min(NEW, T0 + 9 * 60_000)] })
    expect(video().getAttribute('src')).toBe(OLD)
    await act(async () => {
      await video().play()
    })
    at(512.25)
    await settle(9 * 60_000 - 1000) // not yet: the refresh is due one minute before expiry
    expect(urlCalls(fetchMock)).toBe(1)
    await settle(1000)
    expect(urlCalls(fetchMock)).toBe(2)
    // Later (range) requests go to the new URL; the old one is no longer used.
    expect(video().getAttribute('src')).toBe(NEW)
    const play = vi.mocked(HTMLMediaElement.prototype.play)
    play.mockClear()
    act(() => {
      video().currentTime = 0
      video().dispatchEvent(new Event('loadedmetadata'))
    })
    expect(video().currentTime).toBeCloseTo(512.25)
    expect(play).toHaveBeenCalledTimes(1)
    expect(screen.queryByRole('alert')).toBeNull()
    // The next refresh is scheduled from the new expiry, exactly once.
    await settle(9 * 60_000)
    expect(urlCalls(fetchMock)).toBe(3)
  })

  it('refreshes a paused video without reloading it and resumes on the new URL at the same position', async () => {
    const { fetchMock } = await open({ [VIDEO_URL]: [at10min(OLD), at10min(NEW, T0 + 9 * 60_000)] })
    at(42)
    const load = vi.mocked(HTMLMediaElement.prototype.load)
    load.mockClear()
    await settle(9 * 60_000)
    expect(urlCalls(fetchMock)).toBe(2)
    // Paused: nothing is reloaded or played, the position stays.
    expect(video().getAttribute('src')).toBe(OLD)
    expect(load).not.toHaveBeenCalled()
    expect(video().paused).toBe(true)
    expect(video().currentTime).toBeCloseTo(42)
    // Resuming switches to the refreshed URL and continues from 42 s.
    act(() => {
      fireEvent.click(screen.getByRole('button', { name: 'Воспроизвести' }))
    })
    expect(video().getAttribute('src')).toBe(NEW)
    const play = vi.mocked(HTMLMediaElement.prototype.play)
    play.mockClear()
    act(() => {
      video().currentTime = 0
      video().dispatchEvent(new Event('loadedmetadata'))
    })
    expect(video().currentTime).toBeCloseTo(42)
    expect(play).toHaveBeenCalledTimes(1)
    // The refreshed URL is not swapped again on the next play.
    act(() => {
      video().dispatchEvent(new Event('play'))
    })
    expect(video().getAttribute('src')).toBe(NEW)
  })

  it('cancels the scheduled refresh on unmount', async () => {
    const { fetchMock, unmount } = await open({ [VIDEO_URL]: at10min(OLD) })
    unmount()
    await settle(20 * 60_000)
    expect(urlCalls(fetchMock)).toBe(1)
  })

  it('keeps a single refresh schedule across a manual reload', async () => {
    const { fetchMock } = await open({ [VIDEO_URL]: [at10min(OLD), at10min(NEW), at10min(NEW), at10min(NEW)] })
    act(() => {
      video().dispatchEvent(new Event('error')) // not expired: shown to the user
    })
    expect(screen.getByRole('alert')).toHaveTextContent('Не удалось загрузить видео')
    fireEvent.click(screen.getByRole('button', { name: 'Перезагрузить видео' }))
    await settle()
    expect(urlCalls(fetchMock)).toBe(2)
    await settle(8 * 60_000)
    expect(urlCalls(fetchMock)).toBe(2)
    // The first URL's timer was cancelled: exactly one refresh at the reloaded URL's expiry - 60 s.
    await settle(60_000 + 1000)
    expect(urlCalls(fetchMock)).toBe(3)
  })

  it('shows a recoverable error when the refresh fails and retries on request', async () => {
    const { fetchMock } = await open({
      [VIDEO_URL]: [at10min(OLD), { status: 503, body: { code: 'unavailable', message: 'x' } }, at10min(NEW, T0 + 9 * 60_000)],
    })
    at(7)
    await settle(9 * 60_000)
    expect(screen.getByRole('alert')).toHaveTextContent('Не удалось загрузить видео')
    expect(video().getAttribute('src')).toBe(OLD)
    fireEvent.click(screen.getByRole('button', { name: 'Перезагрузить видео' }))
    await settle()
    expect(urlCalls(fetchMock)).toBe(3)
    expect(video().getAttribute('src')).toBe(NEW)
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('re-resolves once on a media error after expiry instead of failing', async () => {
    const { fetchMock } = await open({ [VIDEO_URL]: [{ status: 200, body: { url: OLD, expires_at: new Date(T0 + 30_000).toISOString() } }, at10min(NEW, T0 + 40_000)] })
    at(20)
    vi.setSystemTime(T0 + 40_000) // e.g. the tab slept through the refresh; the old URL is expired
    act(() => {
      video().dispatchEvent(new Event('error'))
    })
    await settle()
    expect(urlCalls(fetchMock)).toBe(2)
    expect(video().getAttribute('src')).toBe(NEW)
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('expires the session when a refresh answers 401', async () => {
    const expire = vi.fn()
    const auth = await import('../auth/AuthProvider')
    const spy = vi.spyOn(auth, 'useOptionalAuth').mockReturnValue({ expire } as unknown as ReturnType<typeof auth.useOptionalAuth>)
    await open({ [VIDEO_URL]: [at10min(OLD), { status: 401, body: { code: 'unauthenticated', message: 'x' } }] })
    expect(expire).not.toHaveBeenCalled()
    await settle(9 * 60_000)
    expect(expire).toHaveBeenCalled()
    spy.mockRestore()
  })
})

describe('playback intent across source swaps', () => {
  // The element's own paused flag is unreliable while a source is swapped or
  // after a fatal error; the player follows the viewer's intent instead.
  const OLD = 'http://storage.example/final.mp4?X-Amz-Signature=old'
  const NEW = 'http://storage.example/final.mp4?X-Amz-Signature=new'
  const at10min = (url: string, from = BASE) => ({ status: 200, body: { url, expires_at: new Date(from + 10 * 60_000).toISOString() } })
  const play = () => vi.mocked(HTMLMediaElement.prototype.play)
  const fire = (type: string) => act(() => { video().dispatchEvent(new Event(type)) })

  async function playingWithLoadedSource(routes: Record<string, RouteReply | RouteReply[]>) {
    const opened = await open(routes)
    fire('loadedmetadata') // the first source works
    fireEvent.click(screen.getByRole('button', { name: 'Воспроизвести' }))
    await act(async () => {})
    expect(video().paused).toBe(false)
    return opened
  }

  it('recovers a fatal storage error during playback on a fresh URL and keeps playing', async () => {
    // Not expired by the client clock (e.g. revoked, or the clocks disagree), no pending URL.
    const { fetchMock } = await playingWithLoadedSource({ [VIDEO_URL]: [at10min(OLD), at10min(NEW)] })
    at(12.5)
    act(() => {
      // Engines report paused=true by the time the fatal error is dispatched.
      Object.defineProperty(video(), 'error', { configurable: true, value: { code: 2 } })
      media.paused.set(video(), true)
      video().dispatchEvent(new Event('pause'))
      video().dispatchEvent(new Event('error'))
    })
    await settle()
    expect(callsTo(fetchMock, 'GET', `/v1/packages/${PKG}/file-url/video/final.mp4`)).toHaveLength(2)
    expect(video().getAttribute('src')).toBe(NEW)
    expect(screen.queryByRole('alert')).toBeNull()
    Object.defineProperty(video(), 'error', { configurable: true, value: null })
    play().mockClear()
    fire('loadstart')
    act(() => {
      video().currentTime = 0
      video().dispatchEvent(new Event('loadedmetadata'))
    })
    expect(video().currentTime).toBeCloseTo(12.5)
    expect(play()).toHaveBeenCalledTimes(1)
  })

  it('a second fatal error before the new source loads is shown, not retried in a loop', async () => {
    const { fetchMock } = await playingWithLoadedSource({ [VIDEO_URL]: [at10min(OLD), at10min(NEW)] })
    fire('error')
    await settle()
    fire('error')
    await settle()
    expect(callsTo(fetchMock, 'GET', `/v1/packages/${PKG}/file-url/video/final.mp4`)).toHaveLength(2)
    expect(screen.getByRole('alert')).toHaveTextContent('Не удалось загрузить видео')
  })

  async function swapWhilePlaying() {
    const opened = await playingWithLoadedSource({ [VIDEO_URL]: [at10min(OLD), at10min(NEW, BASE + 9 * 60_000)] })
    at(30)
    await settle(9 * 60_000) // proactive refresh while playing: the source is swapped
    expect(video().getAttribute('src')).toBe(NEW)
    play().mockClear()
    return opened
  }

  it('a pause event generated by the swap itself does not cancel the automatic resume', async () => {
    await swapWhilePlaying()
    act(() => {
      media.paused.set(video(), true)
      video().dispatchEvent(new Event('pause')) // load algorithm, before loadstart
    })
    fire('loadstart')
    fire('loadedmetadata')
    expect(play()).toHaveBeenCalledTimes(1)
  })

  it('the player button pauses during a swap and the late metadata does not restart playback', async () => {
    await swapWhilePlaying()
    act(() => media.paused.set(video(), true)) // e.g. WebKit: paused while loading, no event
    fire('loadstart')
    expect(screen.getByRole('button', { name: 'Пауза' })).toBeInTheDocument() // intent is still "play"
    fireEvent.click(screen.getByRole('button', { name: 'Пауза' }))
    expect(screen.getByRole('button', { name: 'Воспроизвести' })).toBeInTheDocument()
    fire('loadedmetadata')
    expect(play()).not.toHaveBeenCalled()
  })

  it('a native-controls pause after the swap started cancels the automatic resume', async () => {
    await swapWhilePlaying()
    fire('loadstart')
    act(() => video().pause()) // native controls: the element is still playing (Chromium keeps paused=false)
    fire('loadedmetadata')
    expect(play()).not.toHaveBeenCalled()
  })

  it('hiding the tab before the new source loads cancels the automatic resume', async () => {
    await swapWhilePlaying()
    fire('loadstart')
    act(() => {
      Object.defineProperty(document, 'hidden', { configurable: true, value: true })
      document.dispatchEvent(new Event('visibilitychange'))
    })
    fire('loadedmetadata')
    expect(play()).not.toHaveBeenCalled()
  })

  it('the player button resumes during a swap by intent', async () => {
    await swapWhilePlaying()
    fire('loadstart')
    fireEvent.click(screen.getByRole('button', { name: 'Пауза' }))
    fireEvent.click(screen.getByRole('button', { name: 'Воспроизвести' }))
    play().mockClear()
    fire('loadedmetadata')
    expect(play()).toHaveBeenCalledTimes(1)
  })
})

describe('play requested before the video is ready', () => {
  const URL1 = 'http://storage.example/final.mp4?X-Amz-Signature=one'
  const play = () => vi.mocked(HTMLMediaElement.prototype.play)
  // The default play() mock follows the HTML spec: on an element without a
  // source (networkState NETWORK_EMPTY) play() leaves it unpaused, and the
  // source set later starts playing by itself. The real-browser proof is the
  // e2e test "Play pressed before the signed video URL arrives".
  const pause = () => vi.mocked(HTMLMediaElement.prototype.pause)

  it('hands a Play clicked before the signed URL arrives to the element and never undoes it', async () => {
    let release: (r: Response) => void = () => {}
    const pending = new Promise<Response>((r) => (release = r))
    stubFetch({ [WORDS]: { status: 200, body: LYRICS }, [VIDEO_URL]: () => pending })
    render(<KaraokePlayer packageId={PKG} />)
    await settle()
    expect(video().getAttribute('src')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Воспроизвести' }))
    await act(async () => {})
    expect(screen.getByRole('button', { name: 'Пауза' })).toBeInTheDocument() // intent is "play"
    expect(play()).toHaveBeenCalledTimes(1)
    expect(video().paused).toBe(false)
    pause().mockClear()
    release(new Response(JSON.stringify({ url: URL1, expires_at: new Date(BASE + 600_000).toISOString() }), {
      status: 200, headers: { 'Content-Type': 'application/json' },
    }))
    await settle()
    expect(video().getAttribute('src')).toBe(URL1)
    act(() => {
      video().dispatchEvent(new Event('loadstart'))
      video().dispatchEvent(new Event('loadedmetadata'))
    })
    expect(pause()).not.toHaveBeenCalled()
    expect(video().paused).toBe(false)
    expect(screen.getByRole('button', { name: 'Пауза' })).toBeInTheDocument()
  })

  it('a pause or hidden tab before the first metadata still wins', async () => {
    let release: (r: Response) => void = () => {}
    const pending = new Promise<Response>((r) => (release = r))
    stubFetch({ [WORDS]: { status: 200, body: LYRICS }, [VIDEO_URL]: () => pending })
    render(<KaraokePlayer packageId={PKG} />)
    await settle()
    fireEvent.click(screen.getByRole('button', { name: 'Воспроизвести' }))
    fireEvent.click(screen.getByRole('button', { name: 'Пауза' }))
    release(new Response(JSON.stringify({ url: URL1, expires_at: new Date(BASE + 600_000).toISOString() }), {
      status: 200, headers: { 'Content-Type': 'application/json' },
    }))
    await settle()
    play().mockClear()
    act(() => video().dispatchEvent(new Event('loadedmetadata')))
    expect(play()).not.toHaveBeenCalled()
  })

  it('Play during delayed metadata keeps playing when the metadata arrives', async () => {
    await open()
    fireEvent.click(screen.getByRole('button', { name: 'Воспроизвести' }))
    await act(async () => {})
    play().mockClear()
    act(() => video().dispatchEvent(new Event('loadedmetadata')))
    expect(video().paused).toBe(false)
    expect(screen.getByRole('button', { name: 'Пауза' })).toBeInTheDocument()
  })
})

describe('staff adapter over the shared playback core', () => {
  const OTHER = '8d7c6b5a-4938-4726-9b5c-4d3e2f1a0b9c'
  const OTHER_SRC = 'http://storage.example/karaoke/packages/q/final.mp4?X-Amz-Signature=other'

  it('does not restart loading on an unrelated re-render with the same package', async () => {
    const { fetchMock, rerender } = await open()
    rerender(<KaraokePlayer packageId={PKG} />)
    await settle()
    expect(callsTo(fetchMock, 'GET', `/v1/packages/${PKG}/file-url/video/final.mp4`)).toHaveLength(1)
    expect(callsTo(fetchMock, 'GET', `/v1/packages/${PKG}/files/lyrics/words.json`)).toHaveLength(1)
  })

  it('starts a different package from zero, paused, with its own words', async () => {
    const { fetchMock, rerender } = await open({
      [`GET /v1/packages/${OTHER}/file-url/video/final.mp4`]: signed(OTHER_SRC),
      [`GET /v1/packages/${OTHER}/files/lyrics/words.json`]: { status: 200, body: LYRICS },
    })
    act(() => video().dispatchEvent(new Event('loadedmetadata')))
    fireEvent.click(screen.getByRole('button', { name: 'Воспроизвести' }))
    at(3.7)
    rerender(<KaraokePlayer packageId={OTHER} />)
    await settle()
    expect(video().getAttribute('src')).toBe(OTHER_SRC)
    expect(video().currentTime).toBe(0)
    expect(video().paused).toBe(true)
    expect(screen.getByRole('button', { name: 'Воспроизвести' })).toBeInTheDocument()
    expect(callsTo(fetchMock, 'GET', `/v1/packages/${OTHER}/files/lyrics/words.json`)).toHaveLength(1)
    const play = vi.mocked(HTMLMediaElement.prototype.play)
    play.mockClear()
    act(() => video().dispatchEvent(new Event('loadedmetadata')))
    expect(video().currentTime).toBe(0)
    expect(play).not.toHaveBeenCalled()
  })
})

describe('package player page', () => {
  const PACKAGE: Package = {
    id: PKG, production_id: PRODUCTION, revision_id: REV, version: 2, render_config_hash: 'h'.repeat(64),
    accompaniment_mode: 'synth', soundfont_id: '6a7b8c9d-0e1f-4a2b-8c3d-4e5f6a7b8c9d', duration_ms: 5000, created_by: 'u1', created_at: '2026-11-26T10:00:00Z',
    manifest: {
      format_version: 1, package_id: PKG, revision_id: REV, title: 'Калинка', artist: 'Народная', language: 'ru', duration_ms: 5000,
      soundfont: { id: '6a7b8c9d-0e1f-4a2b-8c3d-4e5f6a7b8c9d', version: '2.0', sha256: 'a'.repeat(64) },
      renderer_versions: { fluidsynth: '2.3.4', ffmpeg: '6.1', worker_format: '1' },
      files: [{ path: 'video/final.mp4', mime: 'video/mp4', size_bytes: 10, sha256: 'b'.repeat(64) }],
    },
  }

  const SEPARATED_PACKAGE: Package = {
    id: PKG, production_id: PRODUCTION, revision_id: REV, version: 3, render_config_hash: 'f'.repeat(64),
    accompaniment_mode: 'demucs_no_vocals', duration_ms: 5000, created_by: 'u1', created_at: '2026-11-26T10:00:00Z',
    manifest: {
      format_version: 2, package_id: PKG, revision_id: REV, title: 'Катюша', artist: 'Народная', language: 'ru', duration_ms: 5000,
      accompaniment: {
        mode: 'demucs_no_vocals', demucs_model: 'htdemucs', mix_version: 'demucs-no-vocals-f32sum-alimiter-1db-v1',
        stems: {
          drums: { sha256: 'c'.repeat(64), size_bytes: 10 },
          bass: { sha256: 'd'.repeat(64), size_bytes: 10 },
          other: { sha256: 'e'.repeat(64), size_bytes: 10 },
        },
      },
      renderer_versions: { ffmpeg: '6.1', worker_format: '2', mix: '1' },
      files: [{ path: 'video/final.mp4', mime: 'video/mp4', size_bytes: 10, sha256: 'b'.repeat(64) }],
    },
  }

  function openPage(extra: Record<string, RouteReply | RouteReply[]> = {}, packageBody: Package = PACKAGE) {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 200, body: { id: 'u1', email: 'e@example.com', role: 'editor' } },
      [`GET /v1/packages/${PKG}`]: { status: 200, body: packageBody },
      [WORDS]: { status: 200, body: LYRICS },
      [VIDEO_URL]: signed(VIDEO_SRC),
      ...extra,
    })
    const router = createMemoryRouter(routes, { initialEntries: [`/packages/${PKG}`] })
    render(<RouterProvider router={router} />)
    return fetchMock
  }

  it('shows synth metadata with SoundFont details, a download link and the player', async () => {
    const fetchMock = openPage()
    await settle()
    expect(screen.getByRole('heading', { name: 'Калинка' })).toBeInTheDocument()
    expect(screen.getByText(/Народная/)).toBeInTheDocument()
    expect(screen.getByText(/Версия 2/)).toBeInTheDocument()
    expect(screen.getByText(/Фонограмма Синтез/)).toBeInTheDocument()
    expect(screen.getByText(/SoundFont 2\.0/)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /Скачать пакет/ })).toHaveAttribute('href', `/v1/packages/${PKG}/download`)
    expect(video().getAttribute('src')).toBe(VIDEO_SRC)
    for (const [url] of fetchMock.mock.calls) expect(String(url)).not.toContain('/source-url')
  })

  it('shows separated v2 metadata without SoundFont and keeps one final.mp4 without an accompaniment switcher', async () => {
    const fetchMock = openPage({}, SEPARATED_PACKAGE)
    await settle()
    expect(screen.getByRole('heading', { name: 'Катюша' })).toBeInTheDocument()
    expect(screen.getByText(/Версия 3/)).toBeInTheDocument()
    expect(screen.getByText(/Фонограмма Оригинал без вокала/)).toBeInTheDocument()
    expect(screen.queryByText(/SoundFont/)).toBeNull()

    expect(document.querySelectorAll('video, audio')).toHaveLength(1)
    expect(video().getAttribute('src')).toBe(VIDEO_SRC)
    expect(callsTo(fetchMock, 'GET', `/v1/packages/${PKG}/file-url/video/final.mp4`)).toHaveLength(1)
    expect(callsTo(fetchMock, 'GET', `/v1/packages/${PKG}/files/lyrics/words.json`)).toHaveLength(1)
    expect(screen.queryByRole('radio')).toBeNull()
    expect(screen.queryByRole('group', { name: 'Источник звука' })).toBeNull()
    for (const [url] of fetchMock.mock.calls) {
      expect(String(url)).not.toContain('/source-url')
      expect(String(url)).not.toContain('/file-url/audio/')
    }
  })

  it('reports an unknown package', async () => {
    openPage({ [`GET /v1/packages/${PKG}`]: { status: 404, body: { code: 'not_found', message: 'Not found' } } })
    await settle()
    expect(screen.getByRole('alert')).toHaveTextContent('Пакет не найден')
    expect(document.querySelector('video')).toBeNull()
  })
})

describe('countdown bar and word fill', () => {
  // The second line follows a 6.5 s instrumental break.
  const BREAK: Lyrics = {
    ...LYRICS,
    duration_ms: 12000,
    lines: [LYRICS.lines[0], { ...LYRICS.lines[1], start_ms: 8500, end_ms: 10500, words: [
      { text: 'четыре', start_ms: 8500, end_ms: 9500, confidence: 1 },
      { text: 'пять', start_ms: 9600, end_ms: 10500, confidence: 1 },
    ] }],
  }
  const bar = () => document.querySelector<HTMLElement>('[data-countdown]')

  it('fills a hidden countdown bar above the next line during a long break', async () => {
    await open({ [WORDS]: { status: 200, body: BREAK } })
    at(5.25)
    expect(bar()).not.toBeNull()
    expect(bar()).toHaveAttribute('aria-hidden', 'true')
    expect(bar()?.style.getPropertyValue('--countdown-progress')).toBe('50%')
    expect(bar()?.nextElementSibling).toHaveTextContent('четыре пять')
    at(8.6)
    expect(bar()).toBeNull()
  })

  it('shows no countdown during a short breath or while a line is sung', async () => {
    await open()
    at(2.2)
    expect(bar()).toBeNull()
    at(0.7)
    expect(bar()).toBeNull()
  })

  it('exposes the sung fraction of the active word', async () => {
    await open()
    at(0.75)
    const word = document.querySelector<HTMLElement>('[data-word][data-state="active"]')
    expect(word).toHaveTextContent('два')
    expect(word?.style.getPropertyValue('--word-progress')).toBe('25%')
    expect(document.querySelector<HTMLElement>('[data-word][data-state="sung"]')?.style.getPropertyValue('--word-progress')).toBe('')
  })
})

describe('original track and wave', () => {
  const ORIGINAL_SRC = 'http://storage.example/karaoke/packages/p/original.m4a?X-Amz-Signature=one'
  const ORIGINAL_SRC_2 = 'http://storage.example/karaoke/packages/p/original.m4a?X-Amz-Signature=two'
  const signedUrl = (url: string, minutes = 10) => ({ url, expires_at: new Date(Date.now() + minutes * 60_000).toISOString() })
  const wavesDoc = {
    version: 1, fps: 30, points: 2, frames: 1, color: '#F4F4F5',
    tracks: { accompaniment: btoa('\x01\xff'), original: btoa('\x02\xfe') },
  }
  // Stable loaders (the core requires them memoized per sourceId).
  const resolveVideo = () => Promise.resolve(signedUrl(VIDEO_SRC))
  const loadWords = () => Promise.resolve(LYRICS)
  type Extra = Partial<Pick<KaraokePlayerCoreProps, 'resolveOriginal' | 'loadWaves'>>
  const core = (extra: Extra, sourceId = 's1') => (
    <KaraokePlayerCore sourceId={sourceId} resolveVideo={resolveVideo} loadWords={loadWords} {...extra} />
  )
  async function renderCore(extra: Extra = {}) {
    const view = render(core(extra))
    await settle()
    return view
  }
  const audio = () => screen.queryByTestId('karaoke-original') as HTMLAudioElement | null
  const fireAudio = (type: string) => act(() => { audio()!.dispatchEvent(new Event(type)) })
  const fireVideo = (type: string) => act(() => { video().dispatchEvent(new Event(type)) })
  const pause = () => vi.mocked(HTMLMediaElement.prototype.pause)
  const FALLBACK = 'Оригинальный трек недоступен — играет минусовка.'

  beforeEach(() => {
    window.localStorage.clear()
    stubCanvas()
  })
  afterEach(() => window.localStorage.clear())

  it('hides both controls for a package without the new files and writes no preference', async () => {
    await renderCore()
    expect(screen.getByRole('group', { name: 'Управление плеером' })).toBeInTheDocument()
    expect(screen.queryByLabelText('Волна')).toBeNull()
    expect(screen.queryByRole('radiogroup', { name: 'Звук' })).toBeNull()
    expect(audio()).toBeNull()
    expect(document.querySelectorAll('video, audio')).toHaveLength(1)
    expect(video().muted).toBe(false)
    expect(window.localStorage.length).toBe(0)
  })

  it('switches to the original without pausing or seeking the video and remembers the choice', async () => {
    await renderCore({ resolveOriginal: () => Promise.resolve(signedUrl(ORIGINAL_SRC)) })
    expect(audio()!.getAttribute('src')).toBe(ORIGINAL_SRC)
    expect(audio()!.muted).toBe(true)
    fireAudio('canplay')
    fireEvent.click(screen.getByRole('button', { name: 'Воспроизвести' }))
    at(2.6, 'timeupdate')
    const pauseCalls = pause().mock.calls.length
    expect(window.localStorage.length).toBe(0)

    fireEvent.click(screen.getByRole('radio', { name: 'Оригинал' }))
    expect(video().muted).toBe(true)
    expect(audio()!.muted).toBe(false)
    expect(pause().mock.calls.length).toBe(pauseCalls)
    expect(video().paused).toBe(false)
    expect(video().currentTime).toBe(2.6)
    expect(screen.getByRole('button', { name: 'Пауза' })).toBeInTheDocument()
    expect(window.localStorage.getItem('karaoke.player.track')).toBe('original')

    fireEvent.click(screen.getByRole('radio', { name: 'Минусовка' }))
    expect(video().muted).toBe(false)
    expect(audio()!.muted).toBe(true)
    expect(video().paused).toBe(false)
    expect(window.localStorage.getItem('karaoke.player.track')).toBe('accompaniment')
  })

  it('keeps the backing track audible until the original can play', async () => {
    window.localStorage.setItem('karaoke.player.track', 'original')
    await renderCore({ resolveOriginal: () => Promise.resolve(signedUrl(ORIGINAL_SRC)) })
    expect(screen.getByRole('radio', { name: 'Оригинал' })).toBeChecked()
    expect(video().muted).toBe(false)
    expect(audio()!.muted).toBe(true)
    expect(screen.getByText('Загрузка оригинала…')).toBeInTheDocument()
    fireAudio('canplay')
    expect(video().muted).toBe(true)
    expect(audio()!.muted).toBe(false)
    expect(screen.queryByText('Загрузка оригинала…')).toBeNull()
  })

  it('keeps the original on the video clock', async () => {
    await renderCore({ resolveOriginal: () => Promise.resolve(signedUrl(ORIGINAL_SRC)) })
    act(() => {
      video().currentTime = 3.5
      video().dispatchEvent(new Event('seeking'))
    })
    expect(audio()!.currentTime).toBe(3.5)
    fireEvent.click(screen.getByRole('button', { name: 'Воспроизвести' }))
    fireVideo('playing')
    expect(audio()!.paused).toBe(false)
    fireEvent.click(screen.getByRole('button', { name: 'Пауза' }))
    expect(audio()!.paused).toBe(true)
  })

  it('retries the original once, then falls back to the backing track with a notice', async () => {
    window.localStorage.setItem('karaoke.player.track', 'original')
    const resolveOriginal = vi.fn(() => Promise.resolve(signedUrl(ORIGINAL_SRC)))
    await renderCore({ resolveOriginal })
    fireAudio('canplay')
    expect(video().muted).toBe(true)
    fireAudio('error')
    await settle()
    expect(resolveOriginal).toHaveBeenCalledTimes(2)
    expect(audio()).not.toBeNull()
    expect(video().muted).toBe(false)
    expect(screen.getByRole('radiogroup', { name: 'Звук' })).toBeInTheDocument()

    fireAudio('error')
    await settle()
    expect(screen.getByText(FALLBACK)).toBeInTheDocument()
    expect(screen.queryByRole('radiogroup', { name: 'Звук' })).toBeNull()
    expect(audio()).toBeNull()
    expect(video().muted).toBe(false)
    expect(resolveOriginal).toHaveBeenCalledTimes(2)
  })

  it('retries the original again after it loaded successfully', async () => {
    const resolveOriginal = vi.fn(() => Promise.resolve(signedUrl(ORIGINAL_SRC)))
    await renderCore({ resolveOriginal })
    fireAudio('error')
    await settle()
    expect(resolveOriginal).toHaveBeenCalledTimes(2)
    fireAudio('canplay')
    fireAudio('error')
    await settle()
    expect(resolveOriginal).toHaveBeenCalledTimes(3)
    expect(screen.queryByText(FALLBACK)).toBeNull()
    expect(screen.getByRole('radiogroup', { name: 'Звук' })).toBeInTheDocument()
    expect(audio()).not.toBeNull()

    fireAudio('error')
    await settle()
    expect(screen.getByText(FALLBACK)).toBeInTheDocument()
    expect(screen.queryByRole('radiogroup', { name: 'Звук' })).toBeNull()
    expect(audio()).toBeNull()
    expect(video().muted).toBe(false)
    expect(resolveOriginal).toHaveBeenCalledTimes(3)
  })

  it('falls back at once on a decode error of the original (a new URL cannot help)', async () => {
    window.localStorage.setItem('karaoke.player.track', 'original')
    const resolveOriginal = vi.fn(() => Promise.resolve(signedUrl(ORIGINAL_SRC)))
    await renderCore({ resolveOriginal })
    fireAudio('canplay')
    act(() => {
      const el = audio()!
      Object.defineProperty(el, 'error', { configurable: true, value: { code: 3, message: 'Failed to decode media' } })
      el.dispatchEvent(new Event('error'))
    })
    await settle()
    expect(resolveOriginal).toHaveBeenCalledTimes(1)
    expect(screen.getByText(FALLBACK)).toBeInTheDocument()
    expect(audio()).toBeNull()
    expect(video().muted).toBe(false)
  })

  it('stops retrying an original that errors again after every successful load', async () => {
    const resolveOriginal = vi.fn(() => Promise.resolve(signedUrl(ORIGINAL_SRC)))
    await renderCore({ resolveOriginal })
    for (let i = 0; i < 6 && audio(); i++) {
      fireAudio('canplay')
      fireAudio('error')
      await settle()
    }
    expect(resolveOriginal).toHaveBeenCalledTimes(4)
    expect(screen.getByText(FALLBACK)).toBeInTheDocument()
    expect(audio()).toBeNull()
  })

  it('falls back when the original URL cannot be resolved', async () => {
    await renderCore({ resolveOriginal: () => Promise.reject(new Error('original_unavailable')) })
    expect(screen.getByText(FALLBACK)).toBeInTheDocument()
    expect(screen.queryByRole('radiogroup', { name: 'Звук' })).toBeNull()
    expect(video().muted).toBe(false)
  })

  it('refreshes the original URL before expiry, but swaps it in only while paused', async () => {
    const resolveOriginal = vi
      .fn<KaraokePlayerCoreProps['resolveVideo']>()
      .mockResolvedValueOnce(signedUrl(ORIGINAL_SRC))
      .mockResolvedValue(signedUrl(ORIGINAL_SRC_2))
    await renderCore({ resolveOriginal })
    fireEvent.click(screen.getByRole('button', { name: 'Воспроизвести' }))
    fireVideo('playing')
    expect(audio()!.paused).toBe(false)
    await settle(10 * 60_000)
    expect(resolveOriginal.mock.calls.length).toBeGreaterThanOrEqual(2)
    expect(audio()!.getAttribute('src')).toBe(ORIGINAL_SRC)
    fireEvent.click(screen.getByRole('button', { name: 'Пауза' }))
    await settle()
    expect(audio()!.getAttribute('src')).toBe(ORIGINAL_SRC_2)
    expect(video().paused).toBe(true)
  })

  it('pauses the original on unmount', async () => {
    const view = await renderCore({ resolveOriginal: () => Promise.resolve(signedUrl(ORIGINAL_SRC)) })
    fireEvent.click(screen.getByRole('button', { name: 'Воспроизвести' }))
    fireVideo('playing')
    const el = audio()!
    expect(el.paused).toBe(false)
    view.unmount()
    expect(el.paused).toBe(true)
  })

  it('offers the wave modes and remembers them', async () => {
    await renderCore({ loadWaves: () => Promise.resolve(wavesDoc) })
    const select = screen.getByLabelText('Волна')
    expect(select).toHaveValue('normal')
    expect(screen.getByTestId('karaoke-wave').getAttribute('data-mode')).toBe('normal')
    expect(window.localStorage.length).toBe(0)
    fireEvent.change(select, { target: { value: 'pale' } })
    expect(screen.getByTestId('karaoke-wave').getAttribute('data-mode')).toBe('pale')
    fireEvent.change(select, { target: { value: 'off' } })
    expect(screen.queryByTestId('karaoke-wave')).toBeNull()
    expect(window.localStorage.getItem('karaoke.player.wave')).toBe('off')
  })

  it('restores a remembered wave mode', async () => {
    window.localStorage.setItem('karaoke.player.wave', 'pale')
    await renderCore({ loadWaves: () => Promise.resolve(wavesDoc) })
    expect(screen.getByLabelText('Волна')).toHaveValue('pale')
    expect(screen.getByTestId('karaoke-wave').getAttribute('data-mode')).toBe('pale')
  })

  it('ignores an invalid or unavailable waves document', async () => {
    const { unmount } = await renderCore({ loadWaves: () => Promise.resolve({ version: 9 }) })
    expect(screen.queryByLabelText('Волна')).toBeNull()
    expect(screen.queryByTestId('karaoke-wave')).toBeNull()
    unmount()
    await renderCore({ loadWaves: () => Promise.reject(new Error('waves_unavailable')) })
    expect(screen.queryByLabelText('Волна')).toBeNull()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('starts a different source with fresh original and wave state', async () => {
    const failing = () => Promise.reject(new Error('original_unavailable'))
    const waves = () => Promise.resolve(wavesDoc)
    const view = await renderCore({ resolveOriginal: failing, loadWaves: waves })
    expect(screen.getByText(FALLBACK)).toBeInTheDocument()
    expect(screen.getByLabelText('Волна')).toBeInTheDocument()

    let resolveNext!: (v: ReturnType<typeof signedUrl>) => void
    const pending = () => new Promise<ReturnType<typeof signedUrl>>((r) => (resolveNext = r))
    const noWaves = () => Promise.resolve({ version: 9 })
    view.rerender(core({ resolveOriginal: pending, loadWaves: noWaves }, 's2'))
    await settle()
    expect(screen.queryByText(FALLBACK)).toBeNull()
    expect(screen.queryByLabelText('Волна')).toBeNull()
    expect(screen.getByRole('radiogroup', { name: 'Звук' })).toBeInTheDocument()
    expect(audio()).toBeNull()
    resolveNext(signedUrl(ORIGINAL_SRC_2))
    await settle()
    expect(audio()!.getAttribute('src')).toBe(ORIGINAL_SRC_2)
  })

  describe('audibility of the original', () => {
    const playSpy = () => vi.mocked(HTMLMediaElement.prototype.play)
    const audioPlays = () => playSpy().mock.contexts.filter((el) => el instanceof HTMLAudioElement).length
    const resolveOriginal = () => Promise.resolve(signedUrl(ORIGINAL_SRC))
    const refuseAudio = () =>
      playSpy().mockImplementation(function (this: HTMLMediaElement) {
        if (this instanceof HTMLAudioElement) return Promise.reject(new DOMException('gesture required', 'NotAllowedError'))
        media.paused.set(this, false)
        this.dispatchEvent(new Event('play'))
        return Promise.resolve()
      })
    const REFUSED = 'Не удалось включить оригинал.'

    it('starts the original inside the Play gesture', async () => {
      window.localStorage.setItem('karaoke.player.track', 'original')
      await renderCore({ resolveOriginal })
      fireAudio('canplay')
      const before = audioPlays()
      fireEvent.click(screen.getByRole('button', { name: 'Воспроизвести' }))
      expect(audioPlays()).toBeGreaterThan(before)
      expect(audio()!.paused).toBe(false)
      expect(audio()!.muted).toBe(false)
      expect(video().muted).toBe(true)
    })

    it('starts a paused original inside the switch gesture while the video plays', async () => {
      await renderCore({ resolveOriginal })
      fireAudio('canplay')
      fireEvent.click(screen.getByRole('button', { name: 'Воспроизвести' }))
      // An engine paused the original (WebKit pauses muted-started media on unmute).
      act(() => media.paused.set(audio()!, true))
      const before = audioPlays()
      fireEvent.click(screen.getByRole('radio', { name: 'Оригинал' }))
      expect(audioPlays()).toBeGreaterThan(before)
      expect(audio()!.paused).toBe(false)
      expect(video().paused).toBe(false)
    })

    it('restarts the original paused by the engine once it becomes heard while the video plays', async () => {
      window.localStorage.setItem('karaoke.player.track', 'original')
      await renderCore({ resolveOriginal })
      fireEvent.click(screen.getByRole('button', { name: 'Воспроизвести' }))
      act(() => media.paused.set(audio()!, true))
      fireAudio('canplay')
      expect(audio()!.paused).toBe(false)
    })

    it('keeps the backing track audible when the browser refuses the original and retries on the next gesture', async () => {
      window.localStorage.setItem('karaoke.player.track', 'original')
      await renderCore({ resolveOriginal })
      fireAudio('canplay')
      refuseAudio()
      fireEvent.click(screen.getByRole('button', { name: 'Воспроизвести' }))
      await settle()
      expect(video().muted).toBe(false)
      expect(audio()!.muted).toBe(true)
      expect(video().paused).toBe(false)
      expect(screen.getByRole('radio', { name: 'Оригинал' })).toBeChecked()
      expect(screen.getByText(REFUSED, { exact: false })).toBeInTheDocument()
      expect(screen.queryByText(FALLBACK)).toBeNull()

      fakeMedia()
      fireEvent.click(screen.getByRole('button', { name: 'Включить оригинал' }))
      await settle()
      expect(audio()!.paused).toBe(false)
      expect(audio()!.muted).toBe(false)
      expect(video().muted).toBe(true)
      expect(screen.queryByText(REFUSED, { exact: false })).toBeNull()
    })

    it('a refused play of the muted original does not block it', async () => {
      await renderCore({ resolveOriginal })
      fireAudio('canplay')
      refuseAudio()
      fireEvent.click(screen.getByRole('button', { name: 'Воспроизвести' }))
      await settle()
      expect(screen.queryByText(REFUSED, { exact: false })).toBeNull()
      fakeMedia()
      fireEvent.click(screen.getByRole('radio', { name: 'Оригинал' }))
      await settle()
      expect(audio()!.paused).toBe(false)
      expect(audio()!.muted).toBe(false)
      expect(video().muted).toBe(true)
    })

    it('keeps the viewer native mute across track switches', async () => {
      await renderCore({ resolveOriginal })
      fireAudio('canplay')
      act(() => {
        video().muted = true
      })
      fireEvent.click(screen.getByRole('radio', { name: 'Оригинал' }))
      expect(video().muted).toBe(true)
      expect(audio()!.muted).toBe(true)
      fireEvent.click(screen.getByRole('radio', { name: 'Минусовка' }))
      expect(video().muted).toBe(true)
      expect(audio()!.muted).toBe(true)
      act(() => {
        video().muted = false
      })
      expect(video().muted).toBe(false)
      expect(audio()!.muted).toBe(true)
    })

    it('native mute and unmute act on the original while it is heard', async () => {
      window.localStorage.setItem('karaoke.player.track', 'original')
      await renderCore({ resolveOriginal })
      fireAudio('canplay')
      expect([video().muted, audio()!.muted]).toEqual([true, false])
      // The native button of the (muted) video is pressed: the original is muted.
      act(() => {
        video().muted = false
      })
      expect([video().muted, audio()!.muted]).toEqual([true, true])
      // Pressed again: the original is heard again, the backing track stays muted.
      act(() => {
        video().muted = false
      })
      expect([video().muted, audio()!.muted]).toEqual([true, false])
      // Switching back keeps the viewer unmuted.
      fireEvent.click(screen.getByRole('radio', { name: 'Минусовка' }))
      expect([video().muted, audio()!.muted]).toEqual([false, true])
    })

    it('copies the video volume to the original when it is attached', async () => {
      let resolveNext!: (v: ReturnType<typeof signedUrl>) => void
      await renderCore({ resolveOriginal: () => new Promise((r) => (resolveNext = r)) })
      act(() => {
        video().volume = 0.3
      })
      resolveNext(signedUrl(ORIGINAL_SRC))
      await settle()
      expect(audio()!.volume).toBe(0.3)
    })

    it('a stalled original lets the backing track be heard until it can play, then resyncs once', async () => {
      window.localStorage.setItem('karaoke.player.track', 'original')
      await renderCore({ resolveOriginal })
      fireAudio('canplay')
      fireEvent.click(screen.getByRole('button', { name: 'Воспроизвести' }))
      expect([video().muted, audio()!.muted]).toEqual([true, false])
      fireAudio('waiting')
      expect([video().muted, audio()!.muted]).toEqual([false, true])
      act(() => {
        video().currentTime = 4
        audio()!.currentTime = 2
      })
      fireAudio('canplay')
      expect([video().muted, audio()!.muted]).toEqual([true, false])
      expect(audio()!.currentTime).toBe(4)
      // Only once: a later canplay without a stall does not seek.
      act(() => {
        video().currentTime = 4.5
      })
      fireAudio('canplay')
      expect(audio()!.currentTime).toBe(4)
    })

    it('a stalled original that resumes without a new canplay is heard again once its time advances', async () => {
      window.localStorage.setItem('karaoke.player.track', 'original')
      await renderCore({ resolveOriginal })
      fireAudio('canplay')
      fireEvent.click(screen.getByRole('button', { name: 'Воспроизвести' }))
      act(() => {
        audio()!.currentTime = 1
      })
      fireAudio('stalled')
      expect([video().muted, audio()!.muted]).toEqual([false, true])
      fireAudio('timeupdate')
      expect([video().muted, audio()!.muted]).toEqual([false, true])
      act(() => {
        audio()!.currentTime = 1.3
      })
      fireAudio('timeupdate')
      expect([video().muted, audio()!.muted]).toEqual([true, false])
    })

    it('draws the wave of the track actually heard', async () => {
      window.localStorage.setItem('karaoke.player.track', 'original')
      await renderCore({ resolveOriginal, loadWaves: () => Promise.resolve(wavesDoc) })
      const drawn = () => screen.getByTestId('karaoke-wave').getAttribute('data-track')
      expect(drawn()).toBe('accompaniment')
      fireAudio('canplay')
      expect(drawn()).toBe('original')
      fireAudio('waiting')
      expect(drawn()).toBe('accompaniment')
      fireAudio('canplay')
      fireEvent.click(screen.getByRole('radio', { name: 'Минусовка' }))
      expect(drawn()).toBe('accompaniment')
    })
  })

  it.each([
    ['refresh first', true],
    ['error first', false],
  ])('a media-error retry batched with the scheduled refresh still falls back when the resolve fails (%s)', async (_, refreshFirst) => {
    const resolveOriginal = vi
      .fn<KaraokePlayerCoreProps['resolveVideo']>()
      .mockResolvedValueOnce(signedUrl(ORIGINAL_SRC))
      .mockRejectedValue(new Error('original_unavailable'))
    window.localStorage.setItem('karaoke.player.track', 'original')
    await renderCore({ resolveOriginal })
    act(() => {
      const el = audio()!
      if (!refreshFirst) el.dispatchEvent(new Event('error'))
      vi.advanceTimersByTime(9 * 60_000)
      if (refreshFirst) el.dispatchEvent(new Event('error'))
    })
    await settle()
    expect(resolveOriginal).toHaveBeenCalledTimes(2)
    expect(screen.getByText(FALLBACK)).toBeInTheDocument()
    expect(screen.queryByText('Загрузка оригинала…')).toBeNull()
    expect(video().muted).toBe(false)
  })

  it('remembers the caption size and high contrast across players', async () => {
    const first = await renderCore()
    fireEvent.change(screen.getByLabelText('Размер субтитров'), { target: { value: 'large' } })
    fireEvent.click(screen.getByLabelText('Высокий контраст'))
    expect(window.localStorage.getItem('karaoke.player.caption-size')).toBe('large')
    expect(window.localStorage.getItem('karaoke.player.contrast')).toBe('high')
    first.unmount()
    await renderCore()
    expect(screen.getByLabelText('Размер субтитров')).toHaveValue('large')
    expect(screen.getByLabelText('Высокий контраст')).toBeChecked()
    expect(screen.getByTestId('karaoke-player').getAttribute('data-contrast')).toBe('high')
    expect(captions().getAttribute('data-size')).toBe('large')
  })
})

describe('staff player original track and wave', () => {
  const ORIGINAL_URL = `GET /v1/packages/${PKG}/file-url/audio/original.m4a`
  const WAVES = `GET /v1/packages/${PKG}/files/visualizer/waves.json`
  const ORIGINAL_SRC = 'http://storage.example/karaoke/packages/p/original.m4a?X-Amz-Signature=one'
  const WAVES_DOC = { version: 1, fps: 30, points: 2, frames: 1, color: '#F4F4F5', tracks: { accompaniment: btoa('\x01\xff') } }
  const ALL_FILES = ['video/final.mp4', 'lyrics/words.json', 'audio/original.m4a', 'visualizer/waves.json']

  beforeEach(() => {
    window.localStorage.clear()
    stubCanvas()
  })

  it('resolves the original and waves only when the manifest lists them', async () => {
    const fetchMock = stubFetch({
      [WORDS]: { status: 200, body: LYRICS },
      [VIDEO_URL]: signed(VIDEO_SRC),
      [ORIGINAL_URL]: signed(ORIGINAL_SRC),
      [WAVES]: { status: 200, body: WAVES_DOC },
    })
    const { unmount } = render(<KaraokePlayer packageId={PKG} files={ALL_FILES} />)
    await settle()
    expect(screen.getByRole('radiogroup', { name: 'Звук' })).toBeInTheDocument()
    expect(screen.getByLabelText('Волна')).toBeInTheDocument()
    expect(screen.getByTestId('karaoke-original').getAttribute('src')).toBe(ORIGINAL_SRC)
    expect(callsTo(fetchMock, 'GET', `/v1/packages/${PKG}/file-url/audio/original.m4a`)).toHaveLength(1)
    expect(callsTo(fetchMock, 'GET', `/v1/packages/${PKG}/files/visualizer/waves.json`)).toHaveLength(1)
    unmount()

    fetchMock.mockClear()
    render(<KaraokePlayer packageId={PKG} files={['video/final.mp4', 'lyrics/words.json']} />)
    await settle()
    expect(screen.queryByRole('radiogroup', { name: 'Звук' })).toBeNull()
    expect(screen.queryByLabelText('Волна')).toBeNull()
    expect(callsTo(fetchMock, 'GET', `/v1/packages/${PKG}/file-url/audio/original.m4a`)).toHaveLength(0)
    expect(callsTo(fetchMock, 'GET', `/v1/packages/${PKG}/files/visualizer/waves.json`)).toHaveLength(0)
  })

  it('package page passes the manifest files to the player', async () => {
    const pkg: Package = {
      id: PKG, production_id: PRODUCTION, revision_id: REV, version: 4, render_config_hash: 'h'.repeat(64),
      accompaniment_mode: 'demucs_no_vocals', duration_ms: 5000, created_by: 'u1', created_at: '2026-11-26T10:00:00Z',
      manifest: {
        format_version: 2, package_id: PKG, revision_id: REV, title: 'Катюша', artist: 'Народная', language: 'ru', duration_ms: 5000,
        accompaniment: {
          mode: 'demucs_no_vocals', demucs_model: 'htdemucs', mix_version: 'demucs-no-vocals-f32sum-alimiter-1db-v1',
          stems: {
            drums: { sha256: 'c'.repeat(64), size_bytes: 10 },
            bass: { sha256: 'd'.repeat(64), size_bytes: 10 },
            other: { sha256: 'e'.repeat(64), size_bytes: 10 },
          },
        },
        renderer_versions: { ffmpeg: '6.1', worker_format: '2', mix: '1' },
        files: ALL_FILES.map((path) => ({ path, mime: 'application/octet-stream', size_bytes: 10, sha256: 'b'.repeat(64) })),
      },
    }
    stubFetch({
      'GET /v1/auth/me': { status: 200, body: { id: 'u1', email: 'e@example.com', role: 'editor' } },
      [`GET /v1/packages/${PKG}`]: { status: 200, body: pkg },
      [WORDS]: { status: 200, body: LYRICS },
      [VIDEO_URL]: signed(VIDEO_SRC),
      [ORIGINAL_URL]: signed(ORIGINAL_SRC),
      [WAVES]: { status: 200, body: WAVES_DOC },
    })
    const router = createMemoryRouter(routes, { initialEntries: [`/packages/${PKG}`] })
    render(<RouterProvider router={router} />)
    await settle()
    expect(screen.getByRole('radiogroup', { name: 'Звук' })).toBeInTheDocument()
    expect(screen.getByLabelText('Волна')).toBeInTheDocument()
  })
})
