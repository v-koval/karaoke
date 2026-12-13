import { act, fireEvent, render, screen } from '@testing-library/react'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { settle } from '../test/settle'
import { callsTo, json, stubFetch, type RouteReply } from '../test/fetchRoutes'
import { EditorPage } from './EditorPage'
import { stubCanvas } from './testCanvas'
import { makeRevision, PRODUCTION, REV1, REV2 } from './testFixtures'

const POST1 = `POST /v1/revisions/${REV1}/children`
const POST_PATH = `/v1/revisions/${REV1}/children`
const PRODUCTION_PATH = `/v1/productions/${PRODUCTION}`
const production = (over = {}) => ({
  id: PRODUCTION, title: 'Калинка', artist: 'Народная', language: 'ru', status: 'needs_editing', created_by: 'u1',
  source_id: 's1', created_at: '2026-11-25T10:00:00Z', updated_at: '2026-11-25T10:00:00Z', ...over,
})

const routes = (extra: Record<string, RouteReply | RouteReply[]> = {}) => ({
  [`GET ${PRODUCTION_PATH}`]: { status: 200, body: production() },
  [`GET /v1/productions/${PRODUCTION}/revisions`]: { status: 200, body: { items: [makeRevision({}, false)] } },
  [`GET /v1/revisions/${REV1}`]: { status: 200, body: makeRevision() },
  [POST1]: () => json(201, makeRevision({ id: REV2, number: 2, version: 2, parent_id: REV1 })),
  'GET /v1/soundfonts': { status: 200, body: { items: [] } },
  [`GET /v1/productions/${PRODUCTION}/covers`]: { status: 200, body: { items: [] } },
  'GET /v1/lyrics-search/status': { status: 200, body: { enabled: false } },
  ...extra,
})

function stubViewport(width: number) {
  vi.stubGlobal('matchMedia', (query: string) => {
    const min = /min-width:\s*(\d+)px/.exec(query)
    return {
      matches: min ? width >= Number(min[1]) : false,
      media: query, onchange: null,
      addEventListener: () => {}, removeEventListener: () => {}, addListener: () => {}, removeListener: () => {}, dispatchEvent: () => false,
    }
  })
}

let router: ReturnType<typeof createMemoryRouter>

/** Opens the editor on the «Текст» tab (most tests edit lyrics) or another one. */
async function open(extra: Record<string, RouteReply | RouteReply[]> = {}, tab = 'Текст') {
  const fetchMock = stubFetch(routes(extra))
  router = createMemoryRouter(
    [
      { path: '/productions/:id', element: <p>Карточка постановки</p> },
      { path: '/productions/:id/editor', element: <EditorPage /> },
    ],
    { initialEntries: [`/productions/${PRODUCTION}/editor`] },
  )
  render(<RouterProvider router={router} />)
  await settle()
  if (screen.queryByRole('tab', { name: tab })) fireEvent.click(screen.getByRole('tab', { name: tab }))
  return fetchMock
}

function commit(label: string | RegExp, value: string) {
  const input = screen.getByLabelText(label)
  fireEvent.change(input, { target: { value } })
  fireEvent.keyDown(input, { key: 'Enter' })
}

const body = (call: unknown[]) => JSON.parse(String((call[1] as RequestInit).body))

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'Date'] })
  stubCanvas()
  stubViewport(1280)
  vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => {})
  vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {})
})
afterEach(() => {
  vi.useRealTimers()
})

describe('EditorPage lyrics, settings and preview', () => {
  it('keeps lyrics, settings and preview available on a phone while the piano roll is hidden', async () => {
    stubViewport(360)
    await open()
    expect(screen.queryByRole('application', { name: /Пианоролл/ })).toBeNull()
    expect(screen.getByLabelText('Текст строки 1')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Отрендерить фрагмент' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('tab', { name: 'Оформление' }))
    expect(screen.getByLabelText('Название')).toBeInTheDocument()
    expect(screen.getByRole('radio', { name: 'Тёмная' })).toBeInTheDocument()
  })

  it('autosaves lyrics edits made on the page together with the score', async () => {
    const fetchMock = await open()
    fireEvent.click(screen.getByRole('button', { name: 'Слова строки 1' }))
    commit('Слово 1', 'Здравствуй')
    await settle(500)
    const posts = callsTo(fetchMock, 'POST', POST_PATH)
    expect(posts).toHaveLength(1)
    expect(body(posts[0]).lyrics.lines[0].text).toBe('Здравствуй')
    expect(body(posts[0]).score).toEqual(makeRevision().score)
  })

  it('autosaves visualizer edits', async () => {
    const fetchMock = await open({}, 'Оформление')
    fireEvent.click(screen.getByRole('radio', { name: 'Светлая' }))
    await settle(500)
    expect(body(callsTo(fetchMock, 'POST', POST_PATH)[0]).visualizer.theme).toBe('light')
  })

  it('lists local lyrics validation errors and does not save them', async () => {
    const bad = makeRevision()
    bad.lyrics!.lines[0].words[0].end_ms = 900
    const fetchMock = await open({ [`GET /v1/revisions/${REV1}`]: { status: 200, body: bad } })
    fireEvent.click(screen.getByRole('button', { name: 'Слова строки 1' }))
    commit('Слово 1', 'Здравствуй')
    await settle(500)
    expect(callsTo(fetchMock, 'POST', POST_PATH)).toHaveLength(0)
    expect(screen.getByText(/\$\.lines\[0\]\.words\[0\]\.end_ms/)).toBeInTheDocument()
    expect(screen.getByLabelText('Текст строки 1')).toHaveValue('Здравствуй')
  })

  it('closes the words of a deleted line, also after undo', async () => {
    await open()
    fireEvent.click(screen.getByRole('button', { name: 'Слова строки 1' }))
    expect(screen.getByRole('group', { name: 'Слова строки 1' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Удалить строку 1' }))
    expect(screen.getByText('В тексте нет строк.')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Отменить правку текста' }))
    expect(screen.getByRole('button', { name: 'Слова строки 1' })).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByRole('group', { name: 'Слова строки 1' })).toBeNull()
  })

  it('applies reference lyrics as one edit that autosaves', async () => {
    const fetchMock = await open()
    fireEvent.click(screen.getByRole('button', { name: 'Эталонный текст' }))
    await settle()
    fireEvent.change(screen.getByLabelText('Эталонный текст песни'), { target: { value: 'Привет мир' } })
    fireEvent.click(screen.getByRole('button', { name: 'Сверить' }))
    fireEvent.click(screen.getByRole('button', { name: 'Применить' }))
    await settle(600)
    const posts = callsTo(fetchMock, 'POST', POST_PATH)
    expect(posts).toHaveLength(1)
    const line = body(posts[0]).lyrics.lines[0]
    expect(line.text).toBe('Привет мир')
    expect(line.words[1]).toEqual({ text: 'мир', start_ms: 500, end_ms: 1100, confidence: 0.4 })
  })
})

describe('EditorPage metadata', () => {
  it('saves title, artist and language through PATCH and explains the language snapshot', async () => {
    const fetchMock = await open({
      [`PATCH ${PRODUCTION_PATH}`]: { status: 200, body: production({ title: 'Калинка-малинка', language: 'en' }) },
    }, 'Оформление')
    expect(screen.getByText(/не переписывает уже распознанный текст/)).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('Название'), { target: { value: 'Калинка-малинка' } })
    fireEvent.change(screen.getByLabelText('Язык исполнения'), { target: { value: 'en' } })
    expect(screen.getByText('Метаданные не сохранены')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Сохранить метаданные' }))
    await settle()
    const patch = callsTo(fetchMock, 'PATCH', PRODUCTION_PATH)
    expect(body(patch[0])).toEqual({ title: 'Калинка-малинка', artist: 'Народная', language: 'en' })
    expect(screen.getByText('Метаданные сохранены')).toBeInTheDocument()
    expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent('Калинка-малинка')
  })

  it('shows a refused metadata save', async () => {
    await open({ [`PATCH ${PRODUCTION_PATH}`]: { status: 422, body: { code: 'validation_failed', message: 'title is required' } } }, 'Оформление')
    fireEvent.change(screen.getByLabelText('Название'), { target: { value: ' ' } })
    fireEvent.click(screen.getByRole('button', { name: 'Сохранить метаданные' }))
    await settle()
    expect(screen.getByRole('alert')).toHaveTextContent('title is required')
  })

  it('blocks leaving with unsaved metadata and saves it on "save and exit"', async () => {
    const fetchMock = await open({ [`PATCH ${PRODUCTION_PATH}`]: { status: 200, body: production({ artist: 'Хор' }) } }, 'Оформление')
    fireEvent.change(screen.getByLabelText('Исполнитель'), { target: { value: 'Хор' } })
    act(() => {
      void router.navigate(`/productions/${PRODUCTION}`)
    })
    await settle()
    expect(screen.getByRole('dialog', { name: 'Есть несохранённые изменения' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Сохранить и выйти' }))
    await settle()
    expect(body(callsTo(fetchMock, 'PATCH', PRODUCTION_PATH)[0])).toMatchObject({ artist: 'Хор' })
    expect(screen.getByText('Карточка постановки')).toBeInTheDocument()
  })
})

function deferredResponse() {
  let resolve!: (r: Response) => void
  const promise = new Promise<Response>((res) => {
    resolve = res
  })
  return { promise, resolve }
}

const titleInput = () => screen.getByLabelText('Название') as HTMLInputElement
const leaveDialog = () => screen.queryByRole('dialog', { name: 'Есть несохранённые изменения' })

describe('EditorPage metadata normalization and draining', () => {
  it('adopts server-normalized values after a save so nothing stays falsely dirty', async () => {
    const fetchMock = await open({ [`PATCH ${PRODUCTION_PATH}`]: { status: 200, body: production({ title: 'Song' }) } }, 'Оформление')
    fireEvent.change(titleInput(), { target: { value: 'Song ' } })
    fireEvent.click(screen.getByRole('button', { name: 'Сохранить метаданные' }))
    await settle()
    expect(body(callsTo(fetchMock, 'PATCH', PRODUCTION_PATH)[0]).title).toBe('Song ')
    expect(titleInput()).toHaveValue('Song')
    expect(screen.getByText('Метаданные сохранены')).toBeInTheDocument()
    act(() => {
      void router.navigate(`/productions/${PRODUCTION}`)
    })
    await settle()
    expect(leaveDialog()).toBeNull()
    expect(screen.getByText('Карточка постановки')).toBeInTheDocument()
  })

  it('keeps a title typed while the save was in flight and stays dirty', async () => {
    const first = deferredResponse()
    await open({ [`PATCH ${PRODUCTION_PATH}`]: () => first.promise }, 'Оформление')
    fireEvent.change(titleInput(), { target: { value: 'Song ' } })
    fireEvent.click(screen.getByRole('button', { name: 'Сохранить метаданные' }))
    await settle()
    fireEvent.change(titleInput(), { target: { value: 'Song 2' } })
    first.resolve(json(200, production({ title: 'Song' })))
    await settle()
    expect(titleInput()).toHaveValue('Song 2')
    expect(screen.getByText('Метаданные не сохранены')).toBeInTheDocument()
    act(() => {
      void router.navigate(`/productions/${PRODUCTION}`)
    })
    await settle()
    expect(leaveDialog()).not.toBeNull()
  })

  it('save and exit waits for metadata typed during an in-flight save to be saved too', async () => {
    const first = deferredResponse()
    const second = deferredResponse()
    const fetchMock = await open({ [`PATCH ${PRODUCTION_PATH}`]: [() => first.promise, () => second.promise] }, 'Оформление')
    fireEvent.change(titleInput(), { target: { value: 'A' } })
    fireEvent.click(screen.getByRole('button', { name: 'Сохранить метаданные' }))
    await settle()
    fireEvent.change(titleInput(), { target: { value: 'B' } })
    act(() => {
      void router.navigate(`/productions/${PRODUCTION}`)
    })
    await settle()
    fireEvent.click(screen.getByRole('button', { name: 'Сохранить и выйти' }))
    await settle()
    first.resolve(json(200, production({ title: 'A' })))
    await settle()
    const patches = callsTo(fetchMock, 'PATCH', PRODUCTION_PATH)
    expect(patches).toHaveLength(2)
    expect(body(patches[1]).title).toBe('B')
    expect(screen.queryByText('Карточка постановки')).toBeNull()
    expect(leaveDialog()).not.toBeNull()
    second.resolve(json(200, production({ title: 'B' })))
    await settle()
    expect(screen.getByText('Карточка постановки')).toBeInTheDocument()
  })

  it('keeps navigation blocked and the newer draft when the later save fails', async () => {
    const first = deferredResponse()
    const fetchMock = await open({
      [`PATCH ${PRODUCTION_PATH}`]: [() => first.promise, { status: 500, body: { code: 'internal_error', message: 'Сбой сервера' } }],
    }, 'Оформление')
    fireEvent.change(titleInput(), { target: { value: 'A' } })
    fireEvent.click(screen.getByRole('button', { name: 'Сохранить метаданные' }))
    await settle()
    fireEvent.change(titleInput(), { target: { value: 'B' } })
    act(() => {
      void router.navigate(`/productions/${PRODUCTION}`)
    })
    await settle()
    fireEvent.click(screen.getByRole('button', { name: 'Сохранить и выйти' }))
    first.resolve(json(200, production({ title: 'A' })))
    await settle()
    expect(callsTo(fetchMock, 'PATCH', PRODUCTION_PATH)).toHaveLength(2)
    expect(leaveDialog()).not.toBeNull()
    expect(screen.getByText('Не удалось сохранить — изменения не потеряны.')).toBeInTheDocument()
    expect(titleInput()).toHaveValue('B')
    expect(screen.queryByText('Карточка постановки')).toBeNull()
  })
})

describe('EditorPage shared media time', () => {
  it('drives the piano roll playhead and the active lyric line from the preview media element', async () => {
    const times = new WeakMap<HTMLMediaElement, number>()
    vi.spyOn(HTMLMediaElement.prototype, 'currentTime', 'get').mockImplementation(function (this: HTMLMediaElement) {
      return times.get(this) ?? 0
    })
    vi.spyOn(HTMLMediaElement.prototype, 'currentTime', 'set').mockImplementation(function (this: HTMLMediaElement, v: number) {
      times.set(this, v)
    })
    await open({ [`GET /v1/productions/${PRODUCTION}/source-url`]: { status: 200, body: { url: 'http://s3/src.mp3', expires_at: '' } } })
    fireEvent.change(screen.getByLabelText('Начало фрагмента, с'), { target: { value: '0' } })
    fireEvent.change(screen.getByLabelText('Конец фрагмента, с'), { target: { value: '4' } })
    fireEvent.click(screen.getByRole('radio', { name: 'Оригинал с вокалом' }))
    await settle()
    act(() => {
      document.querySelector('audio')!.dispatchEvent(new Event('loadedmetadata'))
    })
    fireEvent.change(screen.getByLabelText('Позиция во фрагменте, мс'), { target: { value: '200' } })
    expect(screen.getByTestId('piano-playhead')).toHaveAttribute('data-ms', '200')
    expect(screen.getByRole('listitem', { name: /Строка 1/ })).toHaveClass('active')
    fireEvent.change(screen.getByLabelText('Позиция во фрагменте, мс'), { target: { value: '1500' } })
    expect(screen.getByRole('listitem', { name: /Строка 1/ })).not.toHaveClass('active')
  })
})
