import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { routes } from '../App'
import { callsTo, stubFetch, type RouteReply } from '../test/fetchRoutes'
import { settle } from '../test/settle'
import { findActiveLine, findActiveWord, KaraokePlayer, parseWords } from './KaraokePlayer'
import type { Lyrics } from '../editor/types'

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
const signed = (url: string) => ({ status: 200, body: { url, expires_at: '2026-11-26T10:10:00Z' } })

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

describe('package player page', () => {
  const PACKAGE = {
    id: PKG, production_id: PRODUCTION, revision_id: REV, version: 2, render_config_hash: 'h'.repeat(64),
    soundfont_id: '6a7b8c9d-0e1f-4a2b-8c3d-4e5f6a7b8c9d', duration_ms: 5000, created_by: 'u1', created_at: '2026-11-26T10:00:00Z',
    manifest: {
      format_version: 1, package_id: PKG, revision_id: REV, title: 'Калинка', artist: 'Народная', language: 'ru', duration_ms: 5000,
      soundfont: { id: '6a7b8c9d-0e1f-4a2b-8c3d-4e5f6a7b8c9d', version: '2.0', sha256: 'a'.repeat(64) },
      renderer_versions: { fluidsynth: '2.3.4', ffmpeg: '6.1', worker_format: '1' },
      files: [{ path: 'video/final.mp4', mime: 'video/mp4', size_bytes: 10, sha256: 'b'.repeat(64) }],
    },
  }

  function openPage(extra: Record<string, RouteReply | RouteReply[]> = {}) {
    const fetchMock = stubFetch({
      'GET /v1/auth/me': { status: 200, body: { id: 'u1', email: 'e@example.com', role: 'editor' } },
      [`GET /v1/packages/${PKG}`]: { status: 200, body: PACKAGE },
      [WORDS]: { status: 200, body: LYRICS },
      [VIDEO_URL]: signed(VIDEO_SRC),
      ...extra,
    })
    const router = createMemoryRouter(routes, { initialEntries: [`/packages/${PKG}`] })
    render(<RouterProvider router={router} />)
    return fetchMock
  }

  it('shows the package metadata, a download link and the player', async () => {
    const fetchMock = openPage()
    await settle()
    expect(screen.getByRole('heading', { name: 'Калинка' })).toBeInTheDocument()
    expect(screen.getByText(/Народная/)).toBeInTheDocument()
    expect(screen.getByText(/Версия 2/)).toBeInTheDocument()
    expect(screen.getByText(/SoundFont 2\.0/)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /Скачать пакет/ })).toHaveAttribute('href', `/v1/packages/${PKG}/download`)
    expect(video().getAttribute('src')).toBe(VIDEO_SRC)
    for (const [url] of fetchMock.mock.calls) expect(String(url)).not.toContain('/source-url')
  })

  it('reports an unknown package', async () => {
    openPage({ [`GET /v1/packages/${PKG}`]: { status: 404, body: { code: 'not_found', message: 'Not found' } } })
    await settle()
    expect(screen.getByRole('alert')).toHaveTextContent('Пакет не найден')
    expect(document.querySelector('video')).toBeNull()
  })
})
