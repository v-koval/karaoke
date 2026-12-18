import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { StrictMode, useEffect, useState } from 'react'
import { createMemoryRouter, Link, RouterProvider } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { routes } from '../App'
import type { PlayerDescriptor } from '../api/catalog'
import type { Lyrics } from '../editor/types'
import { callsTo, json, stubFetch, type RouteReply } from '../test/fetchRoutes'
import { participantUser, playerDescriptor, renderWithAuth, videoElement, wordsFixture } from '../test/participantFixtures'
import { settle } from '../test/settle'
import { stubCanvas } from '../editor/testCanvas'
import { ParticipantPlayerPage } from './ParticipantPlayerPage'

const BASE = new Date('2026-12-03T10:15:00Z').getTime()
const PLAYER_PATH = '/v1/catalog/production-1/player'
const PLAYER = `GET ${PLAYER_PATH}`
const HISTORY = 'POST /v1/history/production-1'

const ok = (body: unknown): RouteReply => ({ status: 200, body })
const failure = (status: number, code: string): RouteReply => ({ status, body: { code, message: 'x' } })

function descriptorFor(packageId: string, signature = 'one', issuedAt = BASE, over: Partial<PlayerDescriptor> = {}): PlayerDescriptor {
  const expires_at = new Date(issuedAt + 10 * 60_000).toISOString()
  return playerDescriptor({
    package_id: packageId,
    video: { url: `https://storage.example/${packageId}/final.mp4?signature=${signature}`, expires_at },
    words: { url: `https://storage.example/${packageId}/words.json?signature=${signature}`, expires_at },
    ...over,
  })
}

const wordsSaying = (text: string): Lyrics => {
  const doc = wordsFixture()
  const line = doc.lines[0]
  return { ...doc, lines: [{ ...line, text, words: [{ ...line.words[0], text }] }] }
}

const wordsRoute = (d: PlayerDescriptor) => `GET ${d.words.url}`
const wordsCalls = (m: ReturnType<typeof stubFetch>, d: PlayerDescriptor) => m.mock.calls.filter(([url]) => String(url) === d.words.url)
const staffCalls = (m: ReturnType<typeof stubFetch>) => m.mock.calls.filter(([url]) => String(url).startsWith('/v1/packages'))
const playerCalls = (m: ReturnType<typeof stubFetch>) => callsTo(m, 'GET', PLAYER_PATH)
const historyCalls = (m: ReturnType<typeof stubFetch>) => callsTo(m, 'POST', '/v1/history/production-1')
const captions = () => screen.getByRole('region', { name: 'Субтитры' })

// ---- media element fakes (the element's clock and paused flag) ----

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
  vi.stubGlobal('requestAnimationFrame', () => 1)
  vi.stubGlobal('cancelAnimationFrame', () => {})
}

const fire = (type: string) =>
  act(() => {
    videoElement().dispatchEvent(new Event(type))
  })

function seek(seconds: number) {
  act(() => {
    videoElement().currentTime = seconds
    videoElement().dispatchEvent(new Event('seeked'))
  })
}

async function openPlayer(routeTable: Record<string, RouteReply | RouteReply[]>) {
  const fetchMock = stubFetch({ [HISTORY]: ok({ production_id: 'production-1', last_opened_at: '2026-12-03T10:15:00Z' }), ...routeTable })
  const view = renderWithAuth(<ParticipantPlayerPage />, participantUser(), '/catalog/production-1')
  await settle()
  return { fetchMock, ...view }
}

async function startPlaying() {
  fire('loadedmetadata')
  fireEvent.click(screen.getByRole('button', { name: 'Воспроизвести' }))
  await act(async () => {})
  expect(videoElement().paused).toBe(false)
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'Date'] })
  vi.setSystemTime(BASE)
  fakeMedia()
  window.localStorage.clear()
  window.sessionStorage.clear()
})
afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
})

describe('ParticipantPlayerPage', () => {
  it('plays the latest v2 package and tolerates a history failure without staff requests', async () => {
    const d = descriptorFor('package-v2', 'one', BASE, { accompaniment_mode: 'demucs_no_vocals' })
    const { fetchMock } = await openPlayer({
      [PLAYER]: ok(d),
      [HISTORY]: failure(500, 'internal_error'),
      [wordsRoute(d)]: ok(wordsFixture()),
    })
    expect(screen.getByText('Оригинал без вокала')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Воспроизвести' })).toBeInTheDocument()
    expect(screen.getByText(/историю обновить не удалось/i)).toBeInTheDocument()
    expect(screen.queryByText(/SoundFont|ZIP|manifest|renderer/i)).toBeNull()
    expect(screen.queryByRole('link', { name: /Постановка|Скачать/ })).toBeNull()
    expect(staffCalls(fetchMock)).toHaveLength(0)
    expect(document.querySelectorAll('video, audio')).toHaveLength(1)
    expect(videoElement().getAttribute('src')).toBe(d.video.url)
    expect(videoElement().currentTime).toBe(0)
    expect(within(captions()).getByText('Раз')).toBeInTheDocument()
  })

  it('shows v1 metadata and starts at zero', async () => {
    const d = descriptorFor('package-v1')
    const { fetchMock } = await openPlayer({ [PLAYER]: ok(d), [wordsRoute(d)]: ok(wordsFixture()) })
    expect(screen.getByRole('heading', { name: 'Song One' })).toBeInTheDocument()
    expect(screen.getByText('Artist')).toBeInTheDocument()
    expect(screen.getByText('Русский')).toBeInTheDocument()
    expect(screen.getByText('0:05')).toBeInTheDocument()
    expect(screen.getByText('Синтез')).toBeInTheDocument()
    expect(screen.queryByText(/историю обновить не удалось/i)).toBeNull()
    expect(videoElement().getAttribute('src')).toBe(d.video.url)
    fire('loadedmetadata')
    expect(videoElement().currentTime).toBe(0)
    expect(screen.queryByText(/SoundFont|ZIP|manifest|renderer/i)).toBeNull()
    expect(staffCalls(fetchMock)).toHaveLength(0)
  })

  it('fetches the signed words directly without credentials or a CSRF header', async () => {
    document.cookie = 'karaoke_csrf=token-value'
    const d = descriptorFor('package-v1')
    const { fetchMock } = await openPlayer({ [PLAYER]: ok(d), [wordsRoute(d)]: ok(wordsFixture()) })
    const calls = wordsCalls(fetchMock, d)
    expect(calls).toHaveLength(1)
    const init = (calls[0][1] ?? {}) as RequestInit
    expect(init.credentials).toBe('omit')
    expect(init.method ?? 'GET').toBe('GET')
    expect(new Headers(init.headers).has('X-CSRF-Token')).toBe(false)
    expect(within(captions()).getByText('Раз')).toBeInTheDocument()
  })

  it('reports invalid words but keeps the video playable', async () => {
    const d = descriptorFor('package-v1')
    await openPlayer({ [PLAYER]: ok(d), [wordsRoute(d)]: ok({ schema_version: 1, lines: 'nope' }) })
    expect(screen.getByRole('alert')).toHaveTextContent('Файл субтитров повреждён')
    expect(videoElement().getAttribute('src')).toBe(d.video.url)
  })

  it('reports unavailable words and retries them', async () => {
    const d = descriptorFor('package-v1')
    const { fetchMock } = await openPlayer({
      [PLAYER]: ok(d),
      [wordsRoute(d)]: [failure(403, 'forbidden'), ok(wordsFixture())],
    })
    expect(screen.getByRole('alert')).toHaveTextContent('Не удалось загрузить субтитры')
    fireEvent.click(screen.getByRole('button', { name: 'Загрузить субтитры снова' }))
    await settle()
    expect(wordsCalls(fetchMock, d)).toHaveLength(2)
    expect(within(captions()).getByText('Раз')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('records the history opening exactly once per opening', async () => {
    const d = descriptorFor('package-v1')
    const { fetchMock, unmount } = await openPlayer({ [PLAYER]: ok(d), [wordsRoute(d)]: ok(wordsFixture()) })
    await startPlaying()
    seek(2)
    fireEvent.click(screen.getByRole('button', { name: 'Пауза' }))
    await settle(60_000)
    expect(historyCalls(fetchMock)).toHaveLength(1)
    unmount()
    renderWithAuth(<ParticipantPlayerPage />, participantUser(), '/catalog/production-1')
    await settle()
    expect(historyCalls(fetchMock)).toHaveLength(2)
  })

  it('never stores a playback position', async () => {
    const setItem = vi.spyOn(Storage.prototype, 'setItem')
    const d = descriptorFor('package-v1')
    const { unmount } = await openPlayer({ [PLAYER]: ok(d), [wordsRoute(d)]: ok(wordsFixture()) })
    await startPlaying()
    seek(3.5)
    fireEvent.click(screen.getByRole('button', { name: 'Пауза' }))
    unmount()
    expect(setItem).not.toHaveBeenCalled()
    expect(window.localStorage.length).toBe(0)
    expect(window.sessionStorage.length).toBe(0)
    renderWithAuth(<ParticipantPlayerPage />, participantUser(), '/catalog/production-1')
    await settle()
    fire('loadedmetadata')
    expect(videoElement().currentTime).toBe(0)
  })

  it('a same-package media refresh keeps the position and play intent', async () => {
    const first = descriptorFor('package-v1', 'one')
    const refreshed = descriptorFor('package-v1', 'two', BASE + 9 * 60_000)
    const { fetchMock } = await openPlayer({ [PLAYER]: [ok(first), ok(refreshed)], [wordsRoute(first)]: ok(wordsFixture()) })
    await startPlaying()
    seek(30)
    await settle(9 * 60_000)
    expect(playerCalls(fetchMock)).toHaveLength(2)
    expect(videoElement().getAttribute('src')).toBe(refreshed.video.url)
    const play = vi.mocked(HTMLMediaElement.prototype.play)
    play.mockClear()
    act(() => {
      videoElement().currentTime = 0
      videoElement().dispatchEvent(new Event('loadedmetadata'))
    })
    expect(videoElement().currentTime).toBeCloseTo(30)
    expect(play).toHaveBeenCalledTimes(1)
    expect(wordsCalls(fetchMock, first)).toHaveLength(1)
    expect(fetchMock.mock.calls.filter(([url]) => String(url) === refreshed.words.url)).toHaveLength(0)
    expect(screen.queryByText('Доступна новая версия')).toBeNull()
    expect(screen.queryByRole('alert')).toBeNull()
    expect(historyCalls(fetchMock)).toHaveLength(1)
  })

  it('keeps the old video and words together when a new version is published and switches only on request', async () => {
    const v1 = descriptorFor('package-v1', 'one')
    const v2 = descriptorFor('package-v2', 'one', BASE + 9 * 60_000, { accompaniment_mode: 'demucs_no_vocals' })
    const { fetchMock } = await openPlayer({
      [PLAYER]: [ok(v1), ok(v2)],
      [wordsRoute(v1)]: ok(wordsSaying('Старая')),
      [wordsRoute(v2)]: ok(wordsSaying('Новая')),
    })
    await startPlaying()
    seek(0.5)
    await settle(9 * 60_000)
    expect(playerCalls(fetchMock)).toHaveLength(2)
    // No automatic source swap: the old video keeps playing with the old words.
    expect(videoElement().getAttribute('src')).toBe(v1.video.url)
    expect(videoElement().paused).toBe(false)
    expect(videoElement().currentTime).toBeCloseTo(0.5)
    expect(within(captions()).getByText('Старая')).toBeInTheDocument()
    expect(wordsCalls(fetchMock, v2)).toHaveLength(0)
    expect(screen.getByText('Синтез')).toBeInTheDocument()
    expect(screen.getByText('Доступна новая версия')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).toBeNull()

    const load = vi.mocked(HTMLMediaElement.prototype.load)
    load.mockClear()
    fireEvent.click(screen.getByRole('button', { name: 'Загрузить новую версию' }))
    await settle()
    // The old media is unloaded before the new URL arrives (it cannot replay from zero).
    expect(load).toHaveBeenCalled()
    expect(playerCalls(fetchMock)).toHaveLength(3)
    expect(videoElement().getAttribute('src')).toBe(v2.video.url)
    expect(wordsCalls(fetchMock, v2)).toHaveLength(1)
    expect(videoElement().currentTime).toBe(0)
    expect(videoElement().paused).toBe(true)
    expect(screen.getByRole('button', { name: 'Воспроизвести' })).toBeInTheDocument()
    const play = vi.mocked(HTMLMediaElement.prototype.play)
    play.mockClear()
    fire('loadedmetadata')
    expect(videoElement().currentTime).toBe(0)
    expect(play).not.toHaveBeenCalled()
    expect(within(captions()).getByText('Новая')).toBeInTheDocument()
    expect(screen.getByText('Оригинал без вокала')).toBeInTheDocument()
    expect(screen.queryByText('Доступна новая версия')).toBeNull()
    expect(historyCalls(fetchMock)).toHaveLength(1)
    expect(staffCalls(fetchMock)).toHaveLength(0)
  })

  it('offers loading the new version when the old version can no longer be recovered', async () => {
    const v1 = descriptorFor('package-v1', 'one')
    const v2 = descriptorFor('package-v2', 'one', BASE + 9 * 60_000, { accompaniment_mode: 'demucs_no_vocals' })
    const { fetchMock } = await openPlayer({
      [PLAYER]: [ok(v1), ok(v2)],
      [wordsRoute(v1)]: ok(wordsSaying('Старая')),
      [wordsRoute(v2)]: ok(wordsSaying('Новая')),
    })
    await startPlaying()
    seek(20)
    await settle(9 * 60_000)
    expect(screen.getByText('Доступна новая версия')).toBeInTheDocument()
    // The old URL expires and the media fails: it cannot be re-signed any more.
    vi.setSystemTime(BASE + 10 * 60_000)
    fire('error')
    await settle()
    expect(screen.queryByRole('button', { name: 'Перезагрузить видео' })).toBeNull()
    expect(screen.getByRole('alert')).toHaveTextContent('Эта версия больше недоступна — загрузите новую версию')
    fireEvent.click(screen.getByRole('button', { name: 'Загрузить новую версию' }))
    await settle()
    expect(videoElement().getAttribute('src')).toBe(v2.video.url)
    expect(videoElement().currentTime).toBe(0)
    expect(within(captions()).getByText('Новая')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).toBeNull()
    expect(staffCalls(fetchMock)).toHaveLength(0)
  })

  it('points a words retry after a version change to the new version instead of failing forever', async () => {
    const v1 = descriptorFor('package-v1', 'one')
    const v2 = descriptorFor('package-v2', 'one', BASE + 10 * 60_000)
    const { fetchMock } = await openPlayer({
      [PLAYER]: [ok(v1), ok(v2)],
      [wordsRoute(v1)]: failure(500, 'internal_error'),
      [wordsRoute(v2)]: ok(wordsSaying('Новая')),
    })
    expect(screen.getByRole('alert')).toHaveTextContent('Не удалось загрузить субтитры')
    vi.setSystemTime(BASE + 10 * 60_000) // the signed words URL has expired
    fireEvent.click(screen.getByRole('button', { name: 'Загрузить субтитры снова' }))
    await settle()
    expect(playerCalls(fetchMock)).toHaveLength(2)
    expect(wordsCalls(fetchMock, v1)).toHaveLength(1) // the expired URL is not retried
    expect(screen.queryByRole('button', { name: 'Загрузить субтитры снова' })).toBeNull()
    expect(screen.getByText(/Эта версия больше недоступна/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Загрузить новую версию' }))
    await settle()
    expect(within(captions()).getByText('Новая')).toBeInTheDocument()
  })

  it('re-signs expired words of the same package before retrying them', async () => {
    const first = descriptorFor('package-v1', 'one')
    const resigned = descriptorFor('package-v1', 'two', BASE + 10 * 60_000)
    const { fetchMock } = await openPlayer({
      [PLAYER]: [ok(first), ok(resigned)],
      [wordsRoute(first)]: failure(500, 'internal_error'),
      [wordsRoute(resigned)]: ok(wordsFixture()),
    })
    vi.setSystemTime(BASE + 10 * 60_000)
    fireEvent.click(screen.getByRole('button', { name: 'Загрузить субтитры снова' }))
    await settle()
    expect(wordsCalls(fetchMock, resigned)).toHaveLength(1)
    expect(within(captions()).getByText('Раз')).toBeInTheDocument()
    expect(screen.queryByText(/новая версия/i)).toBeNull()
  })

  it('shows a failed reload and keeps the current version', async () => {
    const v1 = descriptorFor('package-v1', 'one')
    const v2 = descriptorFor('package-v2', 'one', BASE + 9 * 60_000)
    await openPlayer({ [PLAYER]: [ok(v1), ok(v2), failure(500, 'internal_error')], [wordsRoute(v1)]: ok(wordsFixture()) })
    await settle(9 * 60_000)
    fireEvent.click(screen.getByRole('button', { name: 'Загрузить новую версию' }))
    await settle()
    expect(screen.getByRole('alert')).toHaveTextContent('Не удалось загрузить новую версию')
    expect(videoElement().getAttribute('src')).toBe(v1.video.url)
    expect(screen.getByRole('button', { name: 'Загрузить новую версию' })).toBeEnabled()
  })

  it('ignores a scheduled refresh that was in flight when the new version was loaded', async () => {
    const v1 = descriptorFor('package-v1', 'one')
    const v2 = descriptorFor('package-v2', 'one', BASE + 10 * 60_000)
    let releaseRefresh: (r: Response) => void = () => {}
    const { fetchMock } = await openPlayer({
      [PLAYER]: [ok(v1), ok(v2), () => new Promise<Response>((r) => (releaseRefresh = r)), ok(v2)],
      [wordsRoute(v1)]: failure(500, 'internal_error'),
      [wordsRoute(v2)]: ok(wordsSaying('Новая')),
    })
    vi.setSystemTime(BASE + 10 * 60_000)
    fireEvent.click(screen.getByRole('button', { name: 'Загрузить субтитры снова' }))
    await settle()
    expect(screen.getByRole('button', { name: 'Загрузить новую версию' })).toBeInTheDocument()
    await settle(9 * 60_000) // the old source's scheduled refresh starts and hangs
    expect(playerCalls(fetchMock)).toHaveLength(3)
    fireEvent.click(screen.getByRole('button', { name: 'Загрузить новую версию' }))
    await settle()
    expect(videoElement().getAttribute('src')).toBe(v2.video.url)
    const refreshSignal = (playerCalls(fetchMock)[2][1] as RequestInit).signal
    expect(refreshSignal?.aborted).toBe(true)
    releaseRefresh(json(200, v1))
    await settle()
    expect(videoElement().getAttribute('src')).toBe(v2.video.url)
    expect(videoElement().currentTime).toBe(0)
    expect(screen.queryByText(/Доступна новая версия|больше недоступна/)).toBeNull()
    expect(within(captions()).getByText('Новая')).toBeInTheDocument()
  })

  it('aborts a pending reload on unmount', async () => {
    const v1 = descriptorFor('package-v1', 'one')
    const v2 = descriptorFor('package-v2', 'one', BASE + 9 * 60_000)
    let releaseReload: (r: Response) => void = () => {}
    const { fetchMock, unmount } = await openPlayer({
      [PLAYER]: [ok(v1), ok(v2), () => new Promise<Response>((r) => (releaseReload = r))],
      [wordsRoute(v1)]: ok(wordsFixture()),
    })
    await settle(9 * 60_000)
    fireEvent.click(screen.getByRole('button', { name: 'Загрузить новую версию' }))
    await settle()
    expect(screen.getByText('Загрузка новой версии…')).toBeInTheDocument()
    const errors = vi.spyOn(console, 'error')
    unmount()
    releaseReload(json(200, v2))
    await settle()
    expect((playerCalls(fetchMock)[2][1] as RequestInit).signal?.aborted).toBe(true)
    expect(errors).not.toHaveBeenCalled()
  })

  it('abandons a pending reload of one production when navigating to another', async () => {
    const at = (production: string, pkg: string, title: string, issuedAt = BASE) =>
      descriptorFor(pkg, production, issuedAt, { production_id: production, title })
    const a1 = at('a', 'package-a1', 'Song A')
    const a2 = at('a', 'package-a2', 'Song A', BASE + 9 * 60_000)
    const b1 = at('b', 'package-b1', 'Song B')
    let releaseA: (r: Response) => void = () => {}
    const fetchMock = stubFetch({
      'GET /v1/catalog/a/player': [ok(a1), ok(a2), () => new Promise<Response>((r) => (releaseA = r))],
      'GET /v1/catalog/b/player': ok(b1),
      'POST /v1/history/a': ok({ production_id: 'a', last_opened_at: '2026-12-03T10:15:00Z' }),
      'POST /v1/history/b': ok({ production_id: 'b', last_opened_at: '2026-12-03T10:15:00Z' }),
      [wordsRoute(a1)]: ok(wordsSaying('Песня А')),
      [wordsRoute(a2)]: ok(wordsSaying('Песня А2')),
      [wordsRoute(b1)]: ok(wordsSaying('Песня Б')),
    })
    renderWithAuth(
      <>
        <ParticipantPlayerPage />
        <Link to="/catalog/b">Следующая песня</Link>
      </>,
      participantUser(),
      '/catalog/a',
    )
    await settle()
    await settle(9 * 60_000)
    fireEvent.click(screen.getByRole('button', { name: 'Загрузить новую версию' }))
    await settle()
    expect(screen.getByText('Загрузка новой версии…')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('link', { name: 'Следующая песня' }))
    await settle()
    const reloadA = callsTo(fetchMock, 'GET', '/v1/catalog/a/player')[2]
    expect((reloadA[1] as RequestInit).signal?.aborted).toBe(true)
    releaseA(json(200, a2))
    await settle()
    expect(screen.getByRole('heading', { name: 'Song B' })).toBeInTheDocument()
    expect(videoElement().getAttribute('src')).toBe(b1.video.url)
    expect(within(captions()).getByText('Песня Б')).toBeInTheDocument()
    expect(fetchMock.mock.calls.filter(([url]) => String(url) === a2.words.url)).toHaveLength(0)
    expect(callsTo(fetchMock, 'GET', '/v1/catalog/b/player')).toHaveLength(1)
    expect(callsTo(fetchMock, 'POST', '/v1/history/b')).toHaveLength(1)
    expect(callsTo(fetchMock, 'POST', '/v1/history/a')).toHaveLength(1)
    expect(screen.queryByText(/Загрузка новой версии|Доступна новая версия|Не удалось загрузить новую версию/)).toBeNull()
  })

  it('opens once under StrictMode', async () => {
    const d = descriptorFor('package-v1')
    const fetchMock = stubFetch({
      [PLAYER]: ok(d),
      [HISTORY]: ok({ production_id: 'production-1', last_opened_at: '2026-12-03T10:15:00Z' }),
      [wordsRoute(d)]: ok(wordsFixture()),
    })
    // Mounted after the first commit: StrictMode then mounts, unmounts and
    // remounts the page's effects.
    function MountLater() {
      const [shown, setShown] = useState(false)
      useEffect(() => setShown(true), [])
      return shown ? <ParticipantPlayerPage /> : null
    }
    renderWithAuth(
      <StrictMode>
        <MountLater />
      </StrictMode>,
      participantUser(),
      '/catalog/production-1',
    )
    await settle()
    expect(historyCalls(fetchMock)).toHaveLength(1)
    expect(playerCalls(fetchMock)).toHaveLength(1)
    expect(videoElement().getAttribute('src')).toBe(d.video.url)
    expect(within(captions()).getByText('Раз')).toBeInTheDocument()
  })

  it('expires the session when the descriptor answers 401', async () => {
    const { auth } = await openPlayer({ [PLAYER]: failure(401, 'unauthenticated') })
    expect(auth.expire).toHaveBeenCalled()
  })

  it('expires the session when the account is disabled', async () => {
    const { auth } = await openPlayer({ [PLAYER]: failure(403, 'account_disabled') })
    expect(auth.expire).toHaveBeenCalled()
  })

  it('expires the session when a media refresh finds the account disabled', async () => {
    const d = descriptorFor('package-v1')
    const { auth } = await openPlayer({ [PLAYER]: [ok(d), failure(403, 'account_disabled')], [wordsRoute(d)]: ok(wordsFixture()) })
    expect(auth.expire).not.toHaveBeenCalled()
    await settle(9 * 60_000)
    expect(auth.expire).toHaveBeenCalled()
  })

  it('reports an unpublished or unknown production', async () => {
    const { auth } = await openPlayer({ [PLAYER]: failure(404, 'not_found') })
    expect(screen.getByRole('alert')).toHaveTextContent('Песня не найдена')
    expect(document.querySelector('video')).toBeNull()
    expect(auth.expire).not.toHaveBeenCalled()
  })

  it('is mounted at /catalog/:productionId for a signed-in participant', async () => {
    const d = descriptorFor('package-v1')
    stubFetch({
      'GET /v1/auth/me': ok(participantUser()),
      [PLAYER]: ok(d),
      [HISTORY]: ok({ production_id: 'production-1', last_opened_at: '2026-12-03T10:15:00Z' }),
      [wordsRoute(d)]: ok(wordsFixture()),
    })
    const router = createMemoryRouter(routes, { initialEntries: ['/catalog/production-1'] })
    render(<RouterProvider router={router} />)
    await settle()
    expect(screen.getByRole('heading', { name: 'Song One' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Каталог' })).toBeInTheDocument()
    expect(videoElement().getAttribute('src')).toBe(d.video.url)
  })
})

describe('original track and wave', () => {
  const WAVES_DOC = {
    version: 1, fps: 30, points: 2, frames: 1, color: '#F4F4F5', tracks: { accompaniment: btoa('\x01\xff') },
  }
  const withExtras = (packageId: string, signature = 'one', issuedAt = BASE) => {
    const expires_at = new Date(issuedAt + 10 * 60_000).toISOString()
    return descriptorFor(packageId, signature, issuedAt, {
      original: { url: `https://storage.example/${packageId}/original.m4a?signature=${signature}`, expires_at },
      waves: { url: `https://storage.example/${packageId}/waves.json?signature=${signature}`, expires_at },
    })
  }
  const audio = () => screen.queryByTestId('karaoke-original') as HTMLAudioElement | null

  beforeEach(() => {
    stubCanvas()
  })

  it('offers the original track and wave modes when the descriptor has them', async () => {
    const d = withExtras('package-v2')
    const { fetchMock } = await openPlayer({ [PLAYER]: ok(d), [wordsRoute(d)]: ok(wordsFixture()), [`GET ${d.waves!.url}`]: ok(WAVES_DOC) })
    expect(screen.getByRole('radiogroup', { name: 'Звук' })).toBeInTheDocument()
    expect(screen.getByLabelText('Волна')).toBeInTheDocument()
    expect(screen.getByTestId('karaoke-wave')).toBeInTheDocument()
    expect(audio()!.getAttribute('src')).toBe(d.original!.url)
    // The descriptor's signed URLs are used as given: one descriptor request,
    // the waves fetched without credentials, no staff routes.
    expect(playerCalls(fetchMock)).toHaveLength(1)
    const wavesCalls = fetchMock.mock.calls.filter(([url]) => String(url) === d.waves!.url)
    expect(wavesCalls).toHaveLength(1)
    expect((wavesCalls[0][1] as RequestInit).credentials).toBe('omit')
    expect(staffCalls(fetchMock)).toHaveLength(0)
    expect(window.localStorage.length).toBe(0)
  })

  it('shows no new controls for an old descriptor', async () => {
    const d = descriptorFor('package-v1')
    await openPlayer({ [PLAYER]: ok(d), [wordsRoute(d)]: ok(wordsFixture()) })
    expect(screen.getByRole('group', { name: 'Управление плеером' })).toBeInTheDocument()
    expect(screen.queryByRole('radiogroup', { name: 'Звук' })).toBeNull()
    expect(screen.queryByLabelText('Волна')).toBeNull()
    expect(document.querySelectorAll('video, audio')).toHaveLength(1)
  })

  it('leaves the wave out when its file cannot be loaded', async () => {
    const d = withExtras('package-v2')
    await openPlayer({ [PLAYER]: ok(d), [wordsRoute(d)]: ok(wordsFixture()), [`GET ${d.waves!.url}`]: failure(403, 'forbidden') })
    expect(screen.queryByLabelText('Волна')).toBeNull()
    expect(screen.getByRole('radiogroup', { name: 'Звук' })).toBeInTheDocument()
  })

  it('re-signs the original through the descriptor after a media error', async () => {
    const d = withExtras('package-v2', 'one')
    const d2 = withExtras('package-v2', 'two')
    const { fetchMock } = await openPlayer({
      [PLAYER]: [ok(d), ok(d2)],
      [wordsRoute(d)]: ok(wordsFixture()),
      [`GET ${d.waves!.url}`]: ok(WAVES_DOC),
    })
    act(() => { audio()!.dispatchEvent(new Event('error')) })
    await settle()
    expect(playerCalls(fetchMock)).toHaveLength(2)
    expect(audio()!.getAttribute('src')).toBe(d2.original!.url)
    expect(screen.queryByText('Оригинальный трек недоступен — играет минусовка.')).toBeNull()
  })

  it('keeps the current original playing when a newer version appears at its scheduled refresh', async () => {
    const v1 = withExtras('package-v1', 'one')
    const v2 = withExtras('package-v2', 'one', BASE + 9 * 60_000)
    await openPlayer({
      [PLAYER]: [ok(v1), ok(v2)],
      [wordsRoute(v1)]: ok(wordsFixture()),
      [`GET ${v1.waves!.url}`]: ok(WAVES_DOC),
    })
    await startPlaying()
    fire('playing')
    expect(audio()!.paused).toBe(false)
    await settle(9 * 60_000)
    expect(screen.getByText('Доступна новая версия')).toBeInTheDocument()
    expect(audio()!.getAttribute('src')).toBe(v1.original!.url)
    expect(audio()!.paused).toBe(false)
    expect(videoElement().getAttribute('src')).toBe(v1.video.url)
    expect(screen.queryByText('Оригинальный трек недоступен — играет минусовка.')).toBeNull()
    expect(screen.getByRole('radiogroup', { name: 'Звук' })).toBeInTheDocument()
  })
})
