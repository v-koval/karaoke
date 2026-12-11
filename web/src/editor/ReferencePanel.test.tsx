import { fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useRef, useState } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { callsTo, stubFetch, type RouteReply } from '../test/fetchRoutes'
import { applyLyricsAction, createLyricsHistory, type LyricsAction, type LyricsResult } from './lyricsReducer'
import { ReferencePanel } from './ReferencePanel'
import type { Lyrics } from './types'

const PROD = '0b8f8c3e-6a7d-4f1e-9a2b-3c4d5e6f7a8b'
const STATUS = 'GET /v1/lyrics-search/status'
const SEARCH = `GET /v1/productions/${PROD}/lyrics-search`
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
      <output data-testid="doc">{history.present.lines.map((l) => l.text).join(' | ')}</output>
    </>
  )
}

async function setup(routes: Record<string, RouteReply | RouteReply[]>) {
  const fetchMock = stubFetch(routes)
  const user = userEvent.setup()
  render(<Harness />)
  await user.click(screen.getByRole('button', { name: 'Эталонный текст' }))
  return { fetchMock, user }
}

afterEach(() => vi.unstubAllGlobals())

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
    expect(String(callsTo(fetchMock, 'GET', `/v1/productions/${PROD}/lyrics-search`)[0][0])).toContain('duration_ms=10000')
  })

  it('previews, applies as one edit and undoes', async () => {
    const { user } = await setup({ [STATUS]: { status: 200, body: { enabled: false } } })
    fireEvent.change(await screen.findByLabelText('Эталонный текст песни'), { target: { value: 'Раз лист три\nчетыре пять' } })
    await user.click(screen.getByRole('button', { name: 'Сверить' }))
    expect(screen.getByText('Оставлено 4 · заменено 1 · добавлено 0 · удалено 0 · не размещено 0')).toBeInTheDocument()
    expect(screen.getByText('замена:', { exact: false })).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Применить' }))
    expect(screen.getByTestId('doc')).toHaveTextContent('Раз лист три | четыре пять')
    expect(screen.getByText('Текст сверен с эталоном — можно отменить')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Применить' })).not.toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'undo' }))
    expect(screen.getByTestId('doc')).toHaveTextContent('Раз два три | четыре пять')
  })

  it('warns when few words match', async () => {
    const { user } = await setup({ [STATUS]: { status: 200, body: { enabled: false } } })
    fireEvent.change(await screen.findByLabelText('Эталонный текст песни'), { target: { value: 'совсем другие слова здесь' } })
    await user.click(screen.getByRole('button', { name: 'Сверить' }))
    expect(screen.getByText(/другой песни или версии/)).toBeInTheDocument()
  })

  it('reports search failures', async () => {
    const { user } = await setup({
      [STATUS]: { status: 200, body: { enabled: true } },
      [SEARCH]: [
        { status: 200, body: { candidates: [] } },
        { status: 502, body: { code: 'lyrics_search_unavailable', message: 'x' } },
        { status: 429, body: { code: 'rate_limited', message: 'x' } },
      ],
    })
    const find = await screen.findByRole('button', { name: 'Найти в LRCLIB' })
    await user.click(find)
    expect(await screen.findByText('Ничего не найдено')).toBeInTheDocument()
    await user.click(find)
    expect(await screen.findByText(/LRCLIB недоступен/)).toBeInTheDocument()
    await user.click(find)
    expect(await screen.findByText('Слишком часто, попробуйте через пару секунд')).toBeInTheDocument()
  })
})
