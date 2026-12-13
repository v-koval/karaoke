import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { settle } from '../test/settle'
import { callsTo, json, stubFetch, type RouteReply } from '../test/fetchRoutes'
import { EditorPage } from './EditorPage'
import { stubCanvas } from './testCanvas'
import { makeRevision, PRODUCTION, REV1, REV2, REV3 } from './testFixtures'

// These tests mount the whole editor (all three tabs, canvas, preview). Alone the
// longest takes ~1.5 s, but under the full parallel suite it approached the 5 s
// default and a timeout then cascaded into later tests. Give them headroom.
vi.setConfig({ testTimeout: 20_000 })

const LIST = `GET /v1/productions/${PRODUCTION}/revisions`
const POST1 = `POST /v1/revisions/${REV1}/children`
const POST_PATH = `/v1/revisions/${REV1}/children`

const routes = (extra: Record<string, RouteReply | RouteReply[]> = {}) => ({
  [`GET /v1/productions/${PRODUCTION}`]: {
    status: 200,
    body: { id: PRODUCTION, title: 'Калинка', artist: 'Народная', language: 'ru', status: 'needs_editing', created_by: 'u1', source_id: null, created_at: '2026-11-25T10:00:00Z', updated_at: '2026-11-25T10:00:00Z' },
  },
  [LIST]: { status: 200, body: { items: [makeRevision({}, false)] } },
  [`GET /v1/revisions/${REV1}`]: { status: 200, body: makeRevision() },
  [POST1]: () => json(201, makeRevision({ id: REV2, number: 2, version: 2, parent_id: REV1 })),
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

// useBlocker needs a data router, like the app's createBrowserRouter.
function renderEditor() {
  const router = createMemoryRouter(
    [
      { path: '/productions', element: <p>Список постановок</p> },
      { path: '/productions/:id', element: <p>Карточка постановки</p> },
      { path: '/productions/:id/editor', element: <EditorPage /> },
    ],
    { initialEntries: [`/productions/${PRODUCTION}/editor`] },
  )
  render(<RouterProvider router={router} />)
  return router
}

let router: ReturnType<typeof renderEditor>

/** Opens the editor on the «Музыка» tab (most tests edit notes) or another one. */
async function open(extra: Record<string, RouteReply | RouteReply[]> = {}, tab: string | null = 'Музыка') {
  const fetchMock = stubFetch(routes(extra))
  router = renderEditor()
  await settle()
  if (tab && screen.queryByRole('tab', { name: tab })) fireEvent.click(screen.getByRole('tab', { name: tab }))
  return fetchMock
}

const posted = (fetchMock: ReturnType<typeof stubFetch>, i = 0) =>
  JSON.parse(String((callsTo(fetchMock, 'POST', POST_PATH)[i][1] as RequestInit).body))

function type(label: string | RegExp, value: string) {
  fireEvent.change(screen.getByLabelText(label), { target: { value } })
}

const roll = () => screen.getByRole('application', { name: /Пианоролл/ })

function commit(label: string | RegExp, value: string) {
  const input = screen.getByLabelText(label)
  fireEvent.change(input, { target: { value } })
  fireEvent.keyDown(input, { key: 'Enter' })
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'Date'] })
  stubCanvas()
  stubViewport(1280)
})
afterEach(() => {
  vi.useRealTimers()
})

describe('EditorPage tabs', () => {
  it('puts the preview above three tabs and opens «Оформление» first', async () => {
    await open({}, null)
    const tabs = screen.getAllByRole('tab')
    expect(tabs.map((t) => t.textContent)).toEqual(['Оформление', 'Текст', 'Музыка'])
    expect(screen.getByRole('tab', { name: 'Оформление' })).toHaveAttribute('aria-selected', 'true')
    const preview = screen.getByRole('heading', { name: 'Предпросмотр' })
    expect(preview.compareDocumentPosition(screen.getByRole('tablist')) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    const panel = screen.getByRole('tabpanel')
    expect(within(panel).getByRole('heading', { name: 'Оформление' })).toBeInTheDocument()
    expect(within(panel).getByRole('heading', { name: 'Метаданные постановки' })).toBeInTheDocument()
    expect(screen.queryByRole('application')).toBeNull()
  })

  it('shows the lyrics on «Текст» and the piano roll on «Музыка», keeping state across switches', async () => {
    await open({}, null)
    fireEvent.click(screen.getByRole('tab', { name: 'Текст' }))
    expect(within(screen.getByRole('tabpanel')).getByRole('heading', { name: 'Текст и тайминг' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('tab', { name: 'Музыка' }))
    const music = screen.getByRole('tabpanel')
    expect(within(music).getByRole('toolbar', { name: 'Инструменты нот' })).toBeInTheDocument()
    expect(within(music).getByRole('application')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('tab', { name: 'Оформление' }))
    fireEvent.click(screen.getByRole('tab', { name: 'Музыка' }))
    expect(screen.getByRole('application')).toBeInTheDocument()
  })
})

describe('EditorPage states', () => {
  it('shows loading, then the revision and saved status', async () => {
    stubFetch(routes())
    renderEditor()
    expect(screen.getByText('Загрузка редактора…')).toBeInTheDocument()
    await settle()
    expect(screen.getByRole('heading', { name: /Калинка/ })).toBeInTheDocument()
    expect(screen.getByText('Ревизия 1 · версия 1')).toBeInTheDocument()
    expect(screen.getByRole('status', { name: 'Состояние сохранения' })).toHaveTextContent('Сохранено')
    expect(screen.getByRole('link', { name: /К постановке/ })).toHaveAttribute('href', `/productions/${PRODUCTION}`)
  })

  it('explains a production without a revision', async () => {
    await open({ [LIST]: { status: 200, body: { items: [] } } })
    expect(screen.getByText(/Черновик ещё не готов/)).toBeInTheDocument()
  })

  it('shows a load error', async () => {
    await open({ [LIST]: { status: 500, body: { code: 'internal_error', message: 'x' } } })
    expect(screen.getByRole('alert')).toHaveTextContent('Не удалось загрузить ревизию.')
  })

  it('hides the piano roll on narrow screens with an explanation', async () => {
    stubViewport(360)
    await open()
    expect(screen.queryByRole('application')).toBeNull()
    expect(screen.queryByLabelText('Инструмент (GM)')).toBeNull()
    expect(screen.getByText(/Пианоролл доступен на экранах шириной от 768 px/)).toBeInTheDocument()
    expect(screen.getByRole('status', { name: 'Состояние сохранения' })).toHaveTextContent('Сохранено')
  })
})

describe('EditorPage editing', () => {
  it('changes the GM program and autosaves the whole revision', async () => {
    const fetchMock = await open()
    fireEvent.change(screen.getByLabelText('Инструмент (GM)'), { target: { value: '34' } })
    expect(screen.getByRole('status', { name: 'Состояние сохранения' })).toHaveTextContent('Есть несохранённые изменения')
    await settle(500)
    const body = posted(fetchMock)
    expect(body.base_version).toBe(1)
    expect(body.score.tracks[0].program).toBe(34)
    expect(body.lyrics).toEqual(makeRevision().lyrics)
    expect(screen.getByText('Ревизия 2 · версия 2')).toBeInTheDocument()
    expect(screen.getByRole('status', { name: 'Состояние сохранения' })).toHaveTextContent('Сохранено')
  })

  it('edits the selected note from the keyboard only', async () => {
    const fetchMock = await open()
    roll().focus()
    fireEvent.keyDown(roll(), { key: ']' })
    expect(screen.getByLabelText('Высота (0–127)')).toHaveValue(48)
    commit('Высота (0–127)', '52')
    commit('Начало, мс', '250')
    commit('Длительность, мс', '300')
    commit('Громкость ноты (1–127)', '64')
    await settle(500)
    expect(posted(fetchMock).score.tracks[0].notes[0]).toMatchObject({ pitch: 52, start_ms: 250, duration_ms: 300, velocity: 64 })
  })

  it('rejects invalid inspector values with a Russian message', async () => {
    const fetchMock = await open()
    fireEvent.keyDown(roll(), { key: ']' })
    commit('Громкость ноты (1–127)', '200')
    expect(screen.getByText('Введите целое число от 1 до 127')).toBeInTheDocument()
    commit('Длительность, мс', '99999')
    expect(screen.getByText('Введите целое число от 1 до 4000')).toBeInTheDocument()
    await settle(1000)
    expect(callsTo(fetchMock, 'POST', POST_PATH)).toHaveLength(0)
  })

  it('moves a note, undoes and redoes with the keyboard', async () => {
    const fetchMock = await open()
    fireEvent.keyDown(roll(), { key: ']' })
    fireEvent.keyDown(roll(), { key: 'ArrowUp' })
    expect(screen.getByLabelText('Высота (0–127)')).toHaveValue(49)
    fireEvent.keyDown(roll(), { key: 'z', ctrlKey: true })
    expect(screen.getByLabelText('Высота (0–127)')).toHaveValue(48)
    fireEvent.keyDown(roll(), { key: 'Z', ctrlKey: true, shiftKey: true })
    expect(screen.getByLabelText('Высота (0–127)')).toHaveValue(49)
    fireEvent.keyDown(roll(), { key: 'z', metaKey: true })
    fireEvent.keyDown(roll(), { key: 'y', ctrlKey: true })
    expect(screen.getByLabelText('Высота (0–127)')).toHaveValue(49)
    await settle(500)
    expect(posted(fetchMock).score.tracks[0].notes[0].pitch).toBe(49)
  })

  it('leaves native undo to text fields', async () => {
    await open()
    fireEvent.change(screen.getByLabelText('Инструмент (GM)'), { target: { value: '34' } })
    fireEvent.keyDown(screen.getByLabelText('Название дорожки'), { key: 'z', ctrlKey: true })
    expect(screen.getByLabelText('Инструмент (GM)')).toHaveValue('34')
    fireEvent.click(screen.getByRole('button', { name: 'Отменить' }))
    expect(screen.getByLabelText('Инструмент (GM)')).toHaveValue('33')
  })

  it('adds, copies, quantizes and deletes notes from the toolbar', async () => {
    const ids = ['aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee1', 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee2']
    vi.spyOn(crypto, 'randomUUID').mockImplementation(() => ids.shift() as `${string}-${string}-${string}-${string}-${string}`)
    const fetchMock = await open()
    fireEvent.click(screen.getByRole('button', { name: 'Добавить ноту' }))
    expect(screen.getByLabelText('Высота (0–127)')).toHaveValue(60)
    fireEvent.click(screen.getByRole('button', { name: 'Копировать' }))
    commit('Начало, мс', '1740')
    fireEvent.click(screen.getByRole('button', { name: 'Квантовать' }))
    expect(screen.getByLabelText('Начало, мс')).toHaveValue(1500)
    fireEvent.click(screen.getByRole('button', { name: 'Удалить' }))
    expect(screen.getByText('Выберите ноту на пианоролле.')).toBeInTheDocument()
    await settle(500)
    expect(posted(fetchMock).score.tracks[0].notes.map((n: { id: string }) => n.id)).toContain('aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee1')
    expect(posted(fetchMock).score.tracks[0].notes).toHaveLength(3)
  })

  it('edits track mixer fields with channel rules', async () => {
    const fetchMock = await open()
    commit('Название дорожки', 'Бас')
    commit('Громкость дорожки (0–127)', '90')
    commit('Панорама (0–127)', '20')
    const channel = screen.getByLabelText('MIDI-канал')
    expect(within(channel).getByRole('option', { name: '10 (ударные)' })).toBeDisabled()
    fireEvent.change(channel, { target: { value: '3' } })
    fireEvent.click(screen.getByLabelText('Без звука: Бас'))
    await settle(500)
    expect(posted(fetchMock).score.tracks[0]).toMatchObject({ name: 'Бас', volume: 90, pan: 20, channel: 3, muted: true })
  })

  it('keeps solo out of the saved score', async () => {
    const fetchMock = await open()
    fireEvent.click(screen.getByLabelText('Соло: Bass'))
    expect(screen.getByLabelText('Соло: Bass')).toBeChecked()
    await settle(1000)
    expect(callsTo(fetchMock, 'POST', POST_PATH)).toHaveLength(0)
  })

  it('selects drum tracks with channel 10 only', async () => {
    await open()
    fireEvent.click(screen.getByRole('button', { name: 'Drums' }))
    const channel = screen.getByLabelText('MIDI-канал')
    expect(channel).toHaveValue('9')
    expect(within(channel).getByRole('option', { name: '1' })).toBeDisabled()
  })

  it('edits tempos in order with validation', async () => {
    const fetchMock = await open()
    type('Время нового темпа', '2000')
    type('BPM нового темпа', '500')
    fireEvent.click(screen.getByRole('button', { name: 'Добавить темп' }))
    expect(screen.getByText('Темп должен быть от 20 до 400 BPM')).toBeInTheDocument()
    type('BPM нового темпа', '90')
    fireEvent.click(screen.getByRole('button', { name: 'Добавить темп' }))
    type('Время нового темпа', '1000')
    type('BPM нового темпа', '100')
    fireEvent.click(screen.getByRole('button', { name: 'Добавить темп' }))
    type('Время нового темпа', '1000')
    type('BPM нового темпа', '100')
    fireEvent.click(screen.getByRole('button', { name: 'Добавить темп' }))
    expect(screen.getByText('На это время уже есть темп')).toBeInTheDocument()
    expect(screen.getByLabelText('Время темпа 1')).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Удалить темп 1' })).toBeDisabled()
    fireEvent.click(screen.getByRole('button', { name: 'Удалить темп 3' }))
    await settle(500)
    expect(posted(fetchMock).score.tempos).toEqual([{ time_ms: 0, bpm: 120 }, { time_ms: 1000, bpm: 100 }])
  })
})

describe('EditorPage save problems', () => {
  it('offers download and reload on conflict without overwriting', async () => {
    const fetchMock = await open({
      [POST1]: { status: 409, body: { code: 'version_conflict', message: 'x', current_revision_id: REV3, current_version: 5 } },
      [`GET /v1/revisions/${REV3}`]: { status: 200, body: makeRevision({ id: REV3, number: 3, version: 5 }) },
    })
    fireEvent.change(screen.getByLabelText('Инструмент (GM)'), { target: { value: '34' } })
    await settle(500)
    const alert = screen.getByRole('alert')
    expect(alert).toHaveTextContent('Конфликт версий')
    expect(alert).toHaveTextContent('версия 5')
    vi.spyOn(URL, 'createObjectURL').mockReturnValue('blob:x')
    vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {})
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
    fireEvent.click(within(alert).getByRole('button', { name: 'Скачать локальную копию (JSON)' }))
    expect(click).toHaveBeenCalled()
    expect(screen.getByLabelText('Инструмент (GM)')).toHaveValue('34')
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    fireEvent.click(within(alert).getByRole('button', { name: 'Загрузить версию с сервера' }))
    await settle()
    expect(screen.getByText('Ревизия 3 · версия 5')).toBeInTheDocument()
    expect(screen.getByLabelText('Инструмент (GM)')).toHaveValue('33')
    expect(callsTo(fetchMock, 'POST', POST_PATH)).toHaveLength(1)
  })

  it('keeps edits when reload is not confirmed', async () => {
    await open({ [POST1]: { status: 409, body: { code: 'stale_revision', message: 'x', current_revision_id: REV3, current_version: 5 } } })
    fireEvent.change(screen.getByLabelText('Инструмент (GM)'), { target: { value: '34' } })
    await settle(500)
    vi.spyOn(window, 'confirm').mockReturnValue(false)
    fireEvent.click(screen.getByRole('button', { name: 'Загрузить версию с сервера' }))
    await settle()
    expect(screen.getByLabelText('Инструмент (GM)')).toHaveValue('34')
  })

  it('shows offline state and retries', async () => {
    const fetchMock = await open({
      [POST1]: [() => Promise.reject(new TypeError('offline')), () => json(201, makeRevision({ id: REV2, number: 2, version: 2 }))],
    })
    fireEvent.change(screen.getByLabelText('Инструмент (GM)'), { target: { value: '34' } })
    await settle(500)
    expect(screen.getByRole('status', { name: 'Состояние сохранения' })).toHaveTextContent('Нет связи')
    fireEvent.click(screen.getByRole('button', { name: 'Повторить сохранение' }))
    await settle()
    expect(callsTo(fetchMock, 'POST', POST_PATH)).toHaveLength(2)
    expect(screen.getByRole('status', { name: 'Состояние сохранения' })).toHaveTextContent('Сохранено')
  })

  it('lists server validation errors', async () => {
    await open({
      [POST1]: { status: 422, body: { code: 'validation_failed', message: 'x', fields: [{ document: 'score', path: '$.tracks[0].name', message: 'bad name' }] } },
    })
    fireEvent.change(screen.getByLabelText('Инструмент (GM)'), { target: { value: '34' } })
    await settle(500)
    expect(screen.getByRole('alert')).toHaveTextContent('$.tracks[0].name: bad name')
  })
})


function deferred() {
  let resolve!: (r: Response) => void
  const promise = new Promise<Response>((res) => {
    resolve = res
  })
  return { promise, resolve }
}

const backLink = () => screen.getByRole('link', { name: /К постановке/ })
const dialog = () => screen.getByRole('dialog', { name: 'Есть несохранённые изменения' })
const at = () => router.state.location.pathname

describe('EditorPage navigation protection', () => {
  it('navigates normally when everything is saved', async () => {
    await open()
    fireEvent.click(backLink())
    await settle()
    expect(at()).toBe(`/productions/${PRODUCTION}`)
    expect(screen.getByText('Карточка постановки')).toBeInTheDocument()
  })

  it('blocks a link while edits are unsaved and lets the user stay', async () => {
    const fetchMock = await open()
    fireEvent.change(screen.getByLabelText('Инструмент (GM)'), { target: { value: '34' } })
    fireEvent.click(backLink())
    await settle()
    expect(dialog()).toBeInTheDocument()
    expect(at()).toBe(`/productions/${PRODUCTION}/editor`)
    fireEvent.click(within(dialog()).getByRole('button', { name: 'Остаться' }))
    await settle()
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(screen.getByLabelText('Инструмент (GM)')).toHaveValue('34')
    await settle(500)
    expect(callsTo(fetchMock, 'POST', POST_PATH)).toHaveLength(1)
  })

  it('blocks programmatic navigation too', async () => {
    await open()
    fireEvent.change(screen.getByLabelText('Инструмент (GM)'), { target: { value: '34' } })
    await act(async () => {
      await router.navigate('/productions')
    })
    expect(dialog()).toBeInTheDocument()
    expect(at()).toBe(`/productions/${PRODUCTION}/editor`)
  })

  it('saves and then leaves', async () => {
    const fetchMock = await open()
    fireEvent.change(screen.getByLabelText('Инструмент (GM)'), { target: { value: '34' } })
    fireEvent.click(backLink())
    await settle()
    fireEvent.click(within(dialog()).getByRole('button', { name: 'Сохранить и выйти' }))
    await settle()
    expect(posted(fetchMock).score.tracks[0].program).toBe(34)
    expect(at()).toBe(`/productions/${PRODUCTION}`)
  })

  it('waits for the in-flight save and the edits made during it before leaving', async () => {
    const first = deferred()
    const second = deferred()
    const fetchMock = await open({
      [POST1]: () => first.promise,
      [`POST /v1/revisions/${REV2}/children`]: () => second.promise,
    })
    fireEvent.change(screen.getByLabelText('Инструмент (GM)'), { target: { value: '34' } })
    await settle(500)
    expect(screen.getByRole('status', { name: 'Состояние сохранения' })).toHaveTextContent('Сохранение…')
    commit('Панорама (0–127)', '20')
    fireEvent.click(backLink())
    await settle()
    fireEvent.click(within(dialog()).getByRole('button', { name: 'Сохранить и выйти' }))
    await settle()
    expect(at()).toBe(`/productions/${PRODUCTION}/editor`)
    first.resolve(json(201, makeRevision({ id: REV2, number: 2, version: 2 })))
    await settle()
    expect(at()).toBe(`/productions/${PRODUCTION}/editor`)
    const later = callsTo(fetchMock, 'POST', `/v1/revisions/${REV2}/children`)
    expect(later).toHaveLength(1)
    expect(JSON.parse(String((later[0][1] as RequestInit).body)).score.tracks[0]).toMatchObject({ program: 34, pan: 20 })
    second.resolve(json(201, makeRevision({ id: REV3, number: 3, version: 3 })))
    await settle()
    expect(at()).toBe(`/productions/${PRODUCTION}`)
  })

  it('does not leave when save and exit fails', async () => {
    await open({ [POST1]: () => Promise.reject(new TypeError('offline')) })
    fireEvent.change(screen.getByLabelText('Инструмент (GM)'), { target: { value: '34' } })
    fireEvent.click(backLink())
    await settle()
    fireEvent.click(within(dialog()).getByRole('button', { name: 'Сохранить и выйти' }))
    await settle()
    expect(at()).toBe(`/productions/${PRODUCTION}/editor`)
    expect(dialog()).toHaveTextContent('Не удалось сохранить')
    expect(within(dialog()).queryByRole('button', { name: 'Сохранить и выйти' })).toBeNull()
    expect(within(dialog()).getByRole('button', { name: 'Скачать локальную копию и выйти' })).toBeInTheDocument()
  })

  it.each([
    ['conflict', { status: 409, body: { code: 'version_conflict', message: 'x', current_revision_id: REV3, current_version: 5 } }],
    ['offline', () => Promise.reject(new TypeError('offline'))],
    ['invalid', { status: 422, body: { code: 'validation_failed', message: 'x', fields: [] } }],
    ['error', { status: 500, body: { code: 'internal_error', message: 'x' } }],
  ] as const)('offers download and exit for %s local-only work', async (_state, reply) => {
    await open({ [POST1]: reply as RouteReply })
    fireEvent.change(screen.getByLabelText('Инструмент (GM)'), { target: { value: '34' } })
    await settle(500)
    fireEvent.click(backLink())
    await settle()
    expect(within(dialog()).queryByRole('button', { name: 'Сохранить и выйти' })).toBeNull()
    const blobs: Blob[] = []
    vi.spyOn(URL, 'createObjectURL').mockImplementation((b) => {
      blobs.push(b as Blob)
      return 'blob:x'
    })
    vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {})
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
    fireEvent.click(within(dialog()).getByRole('button', { name: 'Скачать локальную копию и выйти' }))
    await settle()
    expect(JSON.parse(await blobs[0].text()).score.tracks[0].program).toBe(34)
    expect(at()).toBe(`/productions/${PRODUCTION}`)
  })

  it('leaves without saving only when explicitly chosen, without aborting the in-flight save', async () => {
    const first = deferred()
    const fetchMock = await open({ [POST1]: () => first.promise })
    fireEvent.change(screen.getByLabelText('Инструмент (GM)'), { target: { value: '34' } })
    await settle(500)
    commit('Панорама (0–127)', '20')
    fireEvent.click(backLink())
    await settle()
    fireEvent.click(within(dialog()).getByRole('button', { name: 'Выйти без сохранения' }))
    await settle()
    expect(at()).toBe(`/productions/${PRODUCTION}`)
    const init = callsTo(fetchMock, 'POST', POST_PATH)[0][1] as RequestInit
    expect(init.signal?.aborted).not.toBe(true)
    first.resolve(json(201, makeRevision({ id: REV2, number: 2, version: 2 })))
    await settle(2000)
    expect(fetchMock.mock.calls.filter((c) => (c[1] as RequestInit | undefined)?.method === 'POST')).toHaveLength(1)
  })
})
