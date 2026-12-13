import { act, fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useRef, useState } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { callsTo, json, stubFetch, type RouteReply } from '../test/fetchRoutes'
import { applyLyricsAction, createLyricsHistory, type LyricsAction, type LyricsResult } from './lyricsReducer'
import { ReferencePanel } from './ReferencePanel'
import type { Lyrics } from './types'

const PROD = '0b8f8c3e-6a7d-4f1e-9a2b-3c4d5e6f7a8b'
const STATUS = 'GET /v1/lyrics-search/status'
const SEARCH = `GET /v1/productions/${PROD}/lyrics-search`
const RECOGNIZED = `GET /v1/productions/${PROD}/recognized-lyrics`
const RECOGNIZED_PATH = `/v1/productions/${PROD}/recognized-lyrics`
const SEARCH_PATH = `/v1/productions/${PROD}/lyrics-search`
const A = '219f3c3b-99b0-4970-a1ed-315f1630bb6b'
const B = '7c1d2e3f-4a5b-4c6d-8e7f-9a0b1c2d3e4f'

function base(): Lyrics {
  return {
    schema_version: 1, duration_ms: 10000, language: 'ru',
    lines: [
      {
        id: A, text: 'Раз два три', start_ms: 1000, end_ms: 3900, confidence: 0.9,
        words: [
          { text: 'Раз', start_ms: 1000, end_ms: 1800, confidence: 0.9 },
          { text: 'два', start_ms: 2000, end_ms: 2600, confidence: 0.4 },
          { text: 'три', start_ms: 3000, end_ms: 3900, confidence: 0.95 },
        ],
      },
      {
        id: B, text: 'четыре пять', start_ms: 5000, end_ms: 7000, confidence: 0.3,
        words: [
          { text: 'четыре', start_ms: 5000, end_ms: 5900, confidence: 0.8 },
          { text: 'пять', start_ms: 6000, end_ms: 7000, confidence: 0.7 },
        ],
      },
    ],
  }
}

function Harness() {
  const [history, setHistory] = useState(() => createLyricsHistory(base()))
  const current = useRef(history)
  const dispatch = (action: LyricsAction): LyricsResult => {
    const r = applyLyricsAction(current.current, action)
    current.current = r.history
    setHistory(r.history)
    return r
  }
  return (
    <>
      <ReferencePanel productionId={PROD} lyrics={history.present} dispatch={dispatch} />
      <button type="button" onClick={() => dispatch({ type: 'history/undo' })}>undo</button>
      <button type="button" onClick={() => dispatch({ type: 'line/text', lineId: B, text: 'четыре пять!' })}>edit</button>
      <output data-testid="doc">{history.present.lines.map((l) => l.text).join(' | ')}</output>
    </>
  )
}

const panelToggle = () => screen.getByRole('button', { name: 'Эталонный текст' })

async function setup(routes: Record<string, RouteReply | RouteReply[]>) {
  const fetchMock = stubFetch(routes)
  const user = userEvent.setup()
  const view = render(<Harness />)
  await user.click(panelToggle())
  return { fetchMock, user, view }
}

async function check(user: ReturnType<typeof userEvent.setup>, text: string) {
  fireEvent.change(await screen.findByLabelText('Эталонный текст песни'), { target: { value: text } })
  await user.click(screen.getByRole('button', { name: 'Сверить' }))
}

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

describe('ReferencePanel', () => {
  it('hides the search when it is disabled on the server; pasting still works', async () => {
    const { fetchMock } = await setup({ [STATUS]: { status: 200, body: { enabled: false } } })
    expect(await screen.findByLabelText('Эталонный текст песни')).toBeInTheDocument()
    expect(callsTo(fetchMock, 'GET', '/v1/lyrics-search/status')).toHaveLength(1)
    expect(screen.queryByRole('button', { name: 'Найти в LRCLIB' })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Сверить' })).toBeDisabled()
  })

  it('searches, lists candidates and loads the chosen text', async () => {
    const { fetchMock, user } = await setup({
      [STATUS]: { status: 200, body: { enabled: true } },
      [SEARCH]: { status: 200, body: { candidates: [{ track: 'Song', artist: 'Band', album: 'Alb', duration_ms: 12000, plain_lyrics: 'Раз лист три\nчетыре пять' }] } },
    })
    const find = await screen.findByRole('button', { name: 'Найти в LRCLIB' })
    expect(screen.getByText(/В lrclib\.net будут отправлены только название и исполнитель/)).toBeInTheDocument()
    await user.click(find)
    await user.click(await screen.findByRole('button', { name: 'Song — Band · Alb · 0:12 (+2 с от записи)' }))
    expect(screen.getByLabelText('Эталонный текст песни')).toHaveValue('Раз лист три\nчетыре пять')
    expect(String(callsTo(fetchMock, 'GET', SEARCH_PATH)[0][0])).toContain('duration_ms=10000')
  })

  it('searches only on the button and only through the API', async () => {
    const { fetchMock, user } = await setup({
      [STATUS]: { status: 200, body: { enabled: true } },
      [SEARCH]: { status: 200, body: { candidates: [] } },
    })
    const find = await screen.findByRole('button', { name: 'Найти в LRCLIB' })
    expect(callsTo(fetchMock, 'GET', SEARCH_PATH)).toHaveLength(0)
    await user.type(screen.getByLabelText('Эталонный текст песни'), 'Раз два')
    expect(callsTo(fetchMock, 'GET', SEARCH_PATH)).toHaveLength(0)
    await user.click(find)
    expect(await screen.findByText('Ничего не найдено')).toBeInTheDocument()
    expect(callsTo(fetchMock, 'GET', SEARCH_PATH)).toHaveLength(1)
    for (const [url] of fetchMock.mock.calls) expect(String(url).startsWith('/v1/')).toBe(true)
  })

  it('previews, applies as one edit and undoes', async () => {
    const { user } = await setup({ [STATUS]: { status: 200, body: { enabled: false } } })
    await check(user, 'Раз лист три\nчетыре пять')
    expect(screen.getByText('Оставлено 4 · заменено 1 · добавлено 0 · удалено 0 · не размещено 0')).toBeInTheDocument()
    expect(screen.getByText('замена:', { exact: false })).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Применить' }))
    expect(screen.getByTestId('doc')).toHaveTextContent('Раз лист три | четыре пять')
    expect(screen.getByText('Текст сверен с эталоном — можно отменить')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Применить' })).not.toBeInTheDocument()
    expect(document.activeElement).toBe(screen.getByLabelText('Эталонный текст песни'))
    await user.click(screen.getByRole('button', { name: 'undo' }))
    expect(screen.getByTestId('doc')).toHaveTextContent('Раз два три | четыре пять')
  })

  it('returns to the text with focus on it', async () => {
    const { user } = await setup({ [STATUS]: { status: 200, body: { enabled: false } } })
    await check(user, 'Раз лист три\nчетыре пять')
    await user.click(screen.getByRole('button', { name: 'Назад к тексту' }))
    expect(screen.queryByRole('button', { name: 'Применить' })).not.toBeInTheDocument()
    expect(document.activeElement).toBe(screen.getByLabelText('Эталонный текст песни'))
  })

  it('alerts when the text already matches the reference', async () => {
    const { user } = await setup({ [STATUS]: { status: 200, body: { enabled: false } } })
    await check(user, 'Раз два три\nчетыре пять')
    await user.click(screen.getByRole('button', { name: 'Применить' }))
    expect(screen.getByRole('alert')).toHaveTextContent('Текст уже совпадает с эталоном')
    expect(screen.getByTestId('doc')).toHaveTextContent('Раз два три | четыре пять')
  })

  it('drops the preview when the lyrics change', async () => {
    const { user } = await setup({ [STATUS]: { status: 200, body: { enabled: false } } })
    await check(user, 'Раз лист три\nчетыре пять')
    expect(screen.getByRole('button', { name: 'Применить' })).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'edit' }))
    expect(screen.queryByRole('button', { name: 'Применить' })).not.toBeInTheDocument()
  })

  it('warns when few words match', async () => {
    const { user } = await setup({ [STATUS]: { status: 200, body: { enabled: false } } })
    await check(user, 'совсем другие слова здесь')
    expect(screen.getByText(/другой песни или версии/)).toBeInTheDocument()
  })

  it('retries the status after a failed request when the panel is reopened', async () => {
    const { fetchMock, user } = await setup({
      [STATUS]: [{ status: 500, body: { code: 'internal', message: 'x' } }, { status: 200, body: { enabled: true } }],
    })
    expect(await screen.findByLabelText('Эталонный текст песни')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Найти в LRCLIB' })).not.toBeInTheDocument()
    await user.click(panelToggle())
    await user.click(panelToggle())
    expect(await screen.findByRole('button', { name: 'Найти в LRCLIB' })).toBeInTheDocument()
    expect(callsTo(fetchMock, 'GET', '/v1/lyrics-search/status')).toHaveLength(2)
  })

  it('reports search failures', async () => {
    const { user } = await setup({
      [STATUS]: { status: 200, body: { enabled: true } },
      [SEARCH]: [
        { status: 200, body: { candidates: [] } },
        { status: 502, body: { code: 'lyrics_search_unavailable', message: 'x' } },
        { status: 429, body: { code: 'rate_limited', message: 'x' } },
        { status: 404, body: { code: 'not_found', message: 'x' } },
        { status: 401, body: { code: 'unauthorized', message: 'x' } },
        () => Promise.reject(new TypeError('offline')),
      ],
    })
    const find = await screen.findByRole('button', { name: 'Найти в LRCLIB' })
    const expectations = [
      'Ничего не найдено',
      /LRCLIB недоступен/,
      'Слишком часто, попробуйте через пару секунд',
      'Запись не найдена или нет доступа',
      'Нет доступа — войдите снова',
      'Нет связи с сервером',
    ]
    for (const text of expectations) {
      await user.click(find)
      expect(await screen.findByText(text)).toBeInTheDocument()
    }
  })

  it('aborts a running search on unmount', async () => {
    let searchSignal: AbortSignal | undefined
    vi.stubGlobal(
      'fetch',
      vi.fn((input: RequestInfo | URL, init: RequestInit = {}) => {
        const url = String(input)
        if (url === '/v1/lyrics-search/status') return Promise.resolve(json(200, { enabled: true }))
        searchSignal = init.signal ?? undefined
        return new Promise<Response>((_, reject) => {
          init.signal?.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')))
        })
      }),
    )
    const consoleError = vi.spyOn(console, 'error')
    const user = userEvent.setup()
    const view = render(<Harness />)
    await user.click(panelToggle())
    await user.click(await screen.findByRole('button', { name: 'Найти в LRCLIB' }))
    expect(screen.getByText('Ищу…')).toBeInTheDocument()
    view.unmount()
    expect(searchSignal?.aborted).toBe(true)
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0))
    })
    expect(consoleError).not.toHaveBeenCalled()
  })

  it('offers the recognized text of the last reprocess as a source', async () => {
    const { user } = await setup({
      [STATUS]: { status: 200, body: { enabled: false } },
      [RECOGNIZED]: { status: 200, body: { text: 'Распознанная строка' } },
    })
    await user.click(await screen.findByRole('button', { name: 'Распознано при повторной обработке' }))
    expect(screen.getByLabelText('Эталонный текст песни')).toHaveValue('Распознанная строка')
  })

  it('hides the recognized source when there is none', async () => {
    const { fetchMock } = await setup({
      [STATUS]: { status: 200, body: { enabled: false } },
      [RECOGNIZED]: { status: 404, body: { code: 'recognized_lyrics_not_found', message: 'x' } },
    })
    await screen.findByLabelText('Эталонный текст песни')
    await vi.waitFor(() => expect(callsTo(fetchMock, 'GET', RECOGNIZED_PATH)).toHaveLength(1))
    expect(screen.queryByRole('button', { name: 'Распознано при повторной обработке' })).toBeNull()
  })

  it('a server error hides the recognized source without breaking the panel', async () => {
    const { fetchMock } = await setup({
      [STATUS]: { status: 200, body: { enabled: false } },
      [RECOGNIZED]: { status: 500, body: { code: 'internal', message: 'x' } },
    })
    await screen.findByLabelText('Эталонный текст песни')
    await vi.waitFor(() => expect(callsTo(fetchMock, 'GET', RECOGNIZED_PATH)).toHaveLength(1))
    expect(screen.queryByRole('button', { name: 'Распознано при повторной обработке' })).toBeNull()
    expect(screen.getByRole('button', { name: 'Сверить' })).toBeInTheDocument()
  })

  it('does not refetch the recognized text when the panel is reopened', async () => {
    const { fetchMock, user } = await setup({
      [STATUS]: { status: 200, body: { enabled: false } },
      [RECOGNIZED]: { status: 200, body: { text: 'Распознанная строка' } },
    })
    await screen.findByRole('button', { name: 'Распознано при повторной обработке' })
    await user.click(panelToggle())
    await user.click(panelToggle())
    expect(await screen.findByRole('button', { name: 'Распознано при повторной обработке' })).toBeInTheDocument()
    expect(callsTo(fetchMock, 'GET', RECOGNIZED_PATH)).toHaveLength(1)
  })
})
