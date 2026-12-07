import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { CatalogResponse, CatalogSort } from '../api/catalog'
import type { HistoryItem } from '../api/library'
import { callsTo, json, stubFetch, type RouteReply } from '../test/fetchRoutes'
import { catalogItem, participantUser, renderWithAuth } from '../test/participantFixtures'
import { CatalogPage } from './CatalogPage'

const defaultCatalog = '/v1/catalog?q=&language=&accompaniment_mode=&sort=newest&limit=24'
const emptyCatalog: CatalogResponse = { items: [], next_cursor: null }

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function renderCatalog({
  catalog = emptyCatalog,
  favorites = { items: [], next_cursor: null },
  history = { items: [], next_cursor: null },
  path = '/',
  routes = {},
}: {
  catalog?: CatalogResponse | RouteReply | RouteReply[]
  favorites?: { items: ReturnType<typeof catalogItem>[]; next_cursor: string | null } | RouteReply | RouteReply[]
  history?: { items: HistoryItem[]; next_cursor: string | null } | RouteReply | RouteReply[]
  path?: string
  routes?: Record<string, RouteReply | RouteReply[]>
} = {}) {
  const asReply = (value: unknown, fallback: unknown): RouteReply | RouteReply[] =>
    typeof value === 'object' && value !== null && ('status' in value || 'items' in value)
      ? 'status' in value
        ? (value as RouteReply)
        : { status: 200, body: value }
      : (value as RouteReply[])
  const fetchMock = stubFetch({
    [`GET ${defaultCatalog}`]: asReply(catalog, emptyCatalog),
    'GET /v1/favorites': asReply(favorites, { items: [], next_cursor: null }),
    'GET /v1/history': asReply(history, { items: [], next_cursor: null }),
    ...routes,
  })
  const view = renderWithAuth(<CatalogPage />, participantUser(), path)
  return { fetchMock, view }
}

beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
  vi.spyOn(Storage.prototype, 'setItem')
})

afterEach(() => {
  expect(Storage.prototype.setItem).not.toHaveBeenCalled()
  expect(localStorage.length).toBe(0)
  expect(sessionStorage.length).toBe(0)
  vi.restoreAllMocks()
})

describe('CatalogPage', () => {
  it('loads independent library sections and appends stable pages', async () => {
    const first = catalogItem('p1')
    const second = catalogItem('p2')
    const opened: HistoryItem = { ...first, last_opened_at: '2026-12-03T10:00:00Z' }
    const { fetchMock } = renderCatalog({
      catalog: { items: [first], next_cursor: 'cursor-1' },
      favorites: { items: [first], next_cursor: null },
      history: { items: [opened], next_cursor: null },
      routes: {
        [`GET ${defaultCatalog}&cursor=cursor-1`]: { status: 200, body: { items: [second], next_cursor: null } },
      },
    })

    const links = await screen.findAllByRole('link', { name: 'Song One' })
    expect(links.length).toBeGreaterThanOrEqual(3)
    for (const link of links) expect(link).toHaveAttribute('href', '/catalog/p1')
    fireEvent.click(screen.getByRole('button', { name: 'Показать ещё' }))

    expect(await within(screen.getByRole('region', { name: 'Каталог' })).findByRole('link', { name: 'Song Two' })).toHaveAttribute(
      'href',
      '/catalog/p2',
    )
    expect(within(screen.getByRole('region', { name: 'Каталог' })).getByRole('link', { name: 'Song One' })).toBeInTheDocument()
    expect(callsTo(fetchMock, 'GET', '/v1/favorites')).toHaveLength(1)
    expect(callsTo(fetchMock, 'GET', '/v1/history')).toHaveLength(1)
  })

  it('searches literal percent and underscore characters through URL search params', async () => {
    const { fetchMock } = renderCatalog({ routes: { 'GET /v1/catalog': { status: 200, body: emptyCatalog } } })
    await screen.findByText('Каталог пуст.')
    const user = userEvent.setup()
    await user.type(screen.getByLabelText('Поиск'), '100%_ Раз')
    await user.click(screen.getByRole('button', { name: 'Найти' }))

    await waitFor(() =>
      expect(fetchMock.mock.calls.some(([url]) => String(url).includes('q=100%25_+%D0%A0%D0%B0%D0%B7'))).toBe(true),
    )
    const searchCall = fetchMock.mock.calls.find(([url]) => String(url).includes('q=100%25_'))!
    expect(searchCall[0]).toBe(
      '/v1/catalog?q=100%25_+%D0%A0%D0%B0%D0%B7&language=&accompaniment_mode=&sort=newest&limit=24',
    )
  })

  it('applies language and accompaniment filters and resets loaded rows', async () => {
    const { fetchMock } = renderCatalog({
      catalog: { items: [catalogItem('p1')], next_cursor: 'cursor-1' },
      routes: { 'GET /v1/catalog': { status: 200, body: { items: [catalogItem('p2')], next_cursor: null } } },
    })
    await within(screen.getByRole('region', { name: 'Каталог' })).findByRole('link', { name: 'Song One' })
    const user = userEvent.setup()
    await user.selectOptions(screen.getByLabelText('Язык'), 'en')
    await waitFor(() => expect(fetchMock.mock.calls.some(([url]) => String(url).includes('language=en'))).toBe(true))
    await user.selectOptions(screen.getByLabelText('Фонограмма'), 'demucs_no_vocals')

    await waitFor(() =>
      expect(
        fetchMock.mock.calls.some(
          ([url]) =>
            String(url).includes('language=en') && String(url).includes('accompaniment_mode=demucs_no_vocals'),
        ),
      ).toBe(true),
    )
    const latest = fetchMock.mock.calls.filter(([url]) => String(url).startsWith('/v1/catalog')).at(-1)!
    expect(latest[0]).toBe(
      '/v1/catalog?q=&language=en&accompaniment_mode=demucs_no_vocals&sort=newest&limit=24',
    )
    expect(await within(screen.getByRole('region', { name: 'Каталог' })).findByRole('link', { name: 'Song Two' })).toBeInTheDocument()
    expect(within(screen.getByRole('region', { name: 'Каталог' })).queryByRole('link', { name: 'Song One' })).not.toBeInTheDocument()
  })

  it.each<CatalogSort>(['newest', 'title', 'artist'])('reads and applies the %s sort from the URL', async (sort) => {
    const fetchMock = stubFetch({
      'GET /v1/catalog': { status: 200, body: emptyCatalog },
      'GET /v1/favorites': { status: 200, body: { items: [], next_cursor: null } },
      'GET /v1/history': { status: 200, body: { items: [], next_cursor: null } },
    })
    renderWithAuth(<CatalogPage />, participantUser(), `/catalog?sort=${sort}`)
    await screen.findByText('Каталог пуст.')
    expect(fetchMock.mock.calls.find(([url]) => String(url).startsWith('/v1/catalog'))?.[0]).toBe(
      `/v1/catalog?q=&language=&accompaniment_mode=&sort=${sort}&limit=24`,
    )
    const user = userEvent.setup()
    await user.selectOptions(screen.getByLabelText('Сортировка'), sort === 'title' ? 'artist' : 'title')
    await waitFor(() =>
      expect(
        fetchMock.mock.calls.some(
          ([url]) => String(url).includes(`sort=${sort === 'title' ? 'artist' : 'title'}`),
        ),
      ).toBe(true),
    )
  })

  it('resets the cursor and old items for a new search', async () => {
    const replacement = catalogItem('p3', { title: 'Replacement' })
    const { fetchMock } = renderCatalog({
      catalog: { items: [catalogItem('p1')], next_cursor: 'cursor-1' },
      routes: {
        [`GET ${defaultCatalog}&cursor=cursor-1`]: { status: 200, body: { items: [catalogItem('p2')], next_cursor: null } },
        'GET /v1/catalog?q=New&language=&accompaniment_mode=&sort=newest&limit=24': {
          status: 200,
          body: { items: [replacement], next_cursor: null },
        },
      },
    })
    const catalog = screen.getByRole('region', { name: 'Каталог' })
    await within(catalog).findByRole('link', { name: 'Song One' })
    fireEvent.click(screen.getByRole('button', { name: 'Показать ещё' }))
    await within(catalog).findByRole('link', { name: 'Song Two' })
    const user = userEvent.setup()
    await user.type(screen.getByLabelText('Поиск'), 'New')
    await user.click(screen.getByRole('button', { name: 'Найти' }))

    expect(await within(catalog).findByRole('link', { name: 'Replacement' })).toBeInTheDocument()
    expect(within(catalog).queryByRole('link', { name: 'Song One' })).not.toBeInTheDocument()
    expect(within(catalog).queryByRole('link', { name: 'Song Two' })).not.toBeInTheDocument()
    expect(fetchMock.mock.calls.at(-1)?.[0]).not.toContain('cursor=')
  })

  it('aborts superseded requests and suppresses late responses', async () => {
    const initial = deferred<Response>()
    const { fetchMock } = renderCatalog({
      catalog: () => initial.promise,
      routes: {
        'GET /v1/catalog?q=&language=en&accompaniment_mode=&sort=newest&limit=24': {
          status: 200,
          body: { items: [catalogItem('p2', { title: 'Current' })], next_cursor: null },
        },
      },
    })
    await waitFor(() => expect(callsTo(fetchMock, 'GET', '/v1/catalog')).toHaveLength(1))
    const user = userEvent.setup()
    await user.selectOptions(screen.getByLabelText('Язык'), 'en')
    expect(await screen.findByRole('link', { name: 'Current' })).toBeInTheDocument()
    expect(fetchMock.mock.calls[0][1]?.signal?.aborted).toBe(true)

    await act(async () => {
      initial.resolve(json(200, { items: [catalogItem('p1', { title: 'Stale' })], next_cursor: null }))
      await initial.promise
    })
    expect(screen.queryByRole('link', { name: 'Stale' })).not.toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Current' })).toBeInTheDocument()
  })

  it('retains loaded rows after an append failure and can retry the same cursor', async () => {
    renderCatalog({
      catalog: { items: [catalogItem('p1')], next_cursor: 'cursor-1' },
      routes: {
        [`GET ${defaultCatalog}&cursor=cursor-1`]: [
          { status: 500, body: { code: 'internal_error', message: 'private' } },
          { status: 200, body: { items: [catalogItem('p2')], next_cursor: null } },
        ],
      },
    })
    const catalog = screen.getByRole('region', { name: 'Каталог' })
    await within(catalog).findByRole('link', { name: 'Song One' })
    fireEvent.click(screen.getByRole('button', { name: 'Показать ещё' }))
    expect(await screen.findByText('Не удалось загрузить следующую страницу.')).toBeInTheDocument()
    expect(within(catalog).getByRole('link', { name: 'Song One' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Показать ещё' }))
    expect(await within(catalog).findByRole('link', { name: 'Song Two' })).toBeInTheDocument()
    expect(within(catalog).getByRole('link', { name: 'Song One' })).toBeInTheDocument()
  })

  it('shows a retryable main failure instead of a false empty state', async () => {
    const { fetchMock } = renderCatalog({
      catalog: [
        { status: 500, body: { code: 'internal_error', message: 'private database detail' } },
        { status: 200, body: { items: [catalogItem('p1')], next_cursor: null } },
      ],
    })
    expect(await screen.findByText('Не удалось загрузить каталог.')).toBeInTheDocument()
    expect(screen.queryByText('Каталог пуст.')).not.toBeInTheDocument()
    expect(screen.queryByText(/private database detail/)).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Повторить' }))
    expect(await screen.findByRole('link', { name: 'Song One' })).toBeInTheDocument()
    expect(callsTo(fetchMock, 'GET', '/v1/catalog')).toHaveLength(2)
  })

  it.each(['favorites', 'history'] as const)('keeps the catalog and other section usable when %s fails', async (failed) => {
    renderCatalog({
      catalog: { items: [catalogItem('p1')], next_cursor: null },
      favorites:
        failed === 'favorites'
          ? { status: 500, body: { code: 'internal_error', message: 'private' } }
          : { items: [catalogItem('p2')], next_cursor: null },
      history:
        failed === 'history'
          ? { status: 500, body: { code: 'internal_error', message: 'private' } }
          : { items: [{ ...catalogItem('p2'), last_opened_at: '2026-12-03T10:00:00Z' }], next_cursor: null },
    })
    expect(await screen.findByRole('link', { name: 'Song One' })).toBeInTheDocument()
    expect(
      await screen.findByText(failed === 'favorites' ? 'Не удалось загрузить избранное.' : 'Не удалось загрузить историю.'),
    ).toBeInTheDocument()
    expect(screen.getAllByRole('link', { name: 'Song Two' }).length).toBeGreaterThanOrEqual(1)
    expect(screen.queryByText('Не удалось загрузить каталог.')).not.toBeInTheDocument()
  })

  it('disables a favorite during mutation, prevents double clicks and updates every representation', async () => {
    const added = deferred<Response>()
    const p1 = catalogItem('p1')
    const { fetchMock } = renderCatalog({
      catalog: { items: [p1], next_cursor: null },
      history: { items: [{ ...p1, last_opened_at: '2026-12-03T10:00:00Z' }], next_cursor: null },
      routes: {
        'PUT /v1/favorites/p1': () => added.promise,
        'GET /v1/favorites': [
          { status: 200, body: { items: [], next_cursor: null } },
          { status: 200, body: { items: [catalogItem('p1', { is_favorite: true })], next_cursor: null } },
        ],
      },
    })
    const catalog = screen.getByRole('region', { name: 'Каталог' })
    const button = await within(catalog).findByRole('button', { name: 'Избранное: Song One' })
    fireEvent.click(button)
    fireEvent.click(button)
    expect(button).toBeDisabled()
    expect(callsTo(fetchMock, 'PUT', '/v1/favorites/p1')).toHaveLength(1)
    expect(button).toHaveAttribute('aria-pressed', 'false')

    await act(async () => {
      added.resolve(json(201))
      await added.promise
    })
    await waitFor(() => {
      for (const favorite of screen.getAllByRole('button', { name: 'Избранное: Song One' })) {
        expect(favorite).toHaveAttribute('aria-pressed', 'true')
      }
    })
    expect(callsTo(fetchMock, 'GET', '/v1/favorites').length).toBeGreaterThanOrEqual(2)
  })

  it('ignores an out-of-order initial favorites response after a mutation refresh', async () => {
    const initialFavorites = deferred<Response>()
    const { fetchMock } = renderCatalog({
      catalog: { items: [catalogItem('p1')], next_cursor: null },
      routes: {
        'GET /v1/favorites': [
          () => initialFavorites.promise,
          { status: 200, body: { items: [catalogItem('p1', { is_favorite: true })], next_cursor: null } },
        ],
        'PUT /v1/favorites/p1': { status: 201 },
      },
    })
    const button = await within(screen.getByRole('region', { name: 'Каталог' })).findByRole('button', {
      name: 'Избранное: Song One',
    })
    fireEvent.click(button)
    expect(await within(screen.getByRole('region', { name: 'Избранное' })).findByRole('link', { name: 'Song One' })).toBeInTheDocument()

    await act(async () => {
      initialFavorites.resolve(json(200, { items: [], next_cursor: null }))
      await initialFavorites.promise
    })
    expect(within(screen.getByRole('region', { name: 'Избранное' })).getByRole('link', { name: 'Song One' })).toBeInTheDocument()
    expect(screen.getAllByRole('button', { name: 'Избранное: Song One' })[0]).toHaveAttribute('aria-pressed', 'true')
    expect(callsTo(fetchMock, 'GET', '/v1/favorites')).toHaveLength(2)
  })

  it('waits for the server before changing favorite state and reports a mutation failure', async () => {
    renderCatalog({
      catalog: { items: [catalogItem('p1')], next_cursor: null },
      routes: { 'PUT /v1/favorites/p1': { status: 500, body: { code: 'internal_error', message: 'private' } } },
    })
    const button = await screen.findByRole('button', { name: 'Избранное: Song One' })
    fireEvent.click(button)
    expect(await screen.findByText('Не удалось изменить избранное.')).toBeInTheDocument()
    expect(button).toHaveAttribute('aria-pressed', 'false')
    expect(button).toBeEnabled()
  })

  it('confirms a single history deletion without calling favorite deletion', async () => {
    const { fetchMock } = renderCatalog({
      history: {
        items: [
          { ...catalogItem('p1'), last_opened_at: '2026-12-03T10:00:00Z' },
          { ...catalogItem('p2'), last_opened_at: '2026-12-03T09:00:00Z' },
        ],
        next_cursor: null,
      },
      routes: { 'DELETE /v1/history/p1': { status: 204 } },
    })
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Удалить из истории: Song One' }))
    expect(callsTo(fetchMock, 'DELETE', '/v1/history/p1')).toHaveLength(0)
    await user.click(screen.getByRole('button', { name: 'Подтвердить удаление' }))
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Удалить из истории: Song One' })).not.toBeInTheDocument())
    expect(screen.getByRole('button', { name: 'Удалить из истории: Song Two' })).toBeInTheDocument()
    expect(callsTo(fetchMock, 'DELETE', '/v1/history/p1')).toHaveLength(1)
    expect(callsTo(fetchMock, 'DELETE', '/v1/favorites/p1')).toHaveLength(0)
  })

  it('confirms clear-all history without deleting favorites', async () => {
    const { fetchMock } = renderCatalog({
      favorites: { items: [catalogItem('p1', { is_favorite: true })], next_cursor: null },
      history: { items: [{ ...catalogItem('p1'), last_opened_at: '2026-12-03T10:00:00Z' }], next_cursor: null },
      routes: { 'DELETE /v1/history': { status: 204 } },
    })
    const user = userEvent.setup()
    await user.click(await screen.findByRole('button', { name: 'Очистить историю' }))
    expect(callsTo(fetchMock, 'DELETE', '/v1/history')).toHaveLength(0)
    await user.click(screen.getByRole('button', { name: 'Подтвердить очистку' }))
    expect(await screen.findByText('История открытий пока пуста.')).toBeInTheDocument()
    expect(within(screen.getByRole('region', { name: 'Избранное' })).getByRole('link', { name: 'Song One' })).toBeInTheDocument()
    expect(callsTo(fetchMock, 'DELETE', '/v1/history')).toHaveLength(1)
    expect(callsTo(fetchMock, 'DELETE', '/v1/favorites/p1')).toHaveLength(0)
  })

  it('expires the session on a 401 response', async () => {
    const { view } = renderCatalog({ catalog: { status: 401, body: { code: 'unauthenticated', message: 'private' } } })
    await waitFor(() => expect(view.auth.expire).toHaveBeenCalled())
  })

  it('expires a disabled account on a 403 account_disabled response', async () => {
    const { view } = renderCatalog({
      favorites: { status: 403, body: { code: 'account_disabled', message: 'private account state' } },
    })
    await waitFor(() => expect(view.auth.expire).toHaveBeenCalled())
    expect(screen.queryByText(/private account state/)).not.toBeInTheDocument()
  })

  it('never stores passwords, challenges, signed URLs, library data or playback position', async () => {
    renderCatalog({
      catalog: {
        items: [
          catalogItem('p1', {
            title: 'password-12345 challenge nonce https://storage.example/video?signature=secret',
          }),
        ],
        next_cursor: null,
      },
      history: { items: [{ ...catalogItem('p1'), last_opened_at: '2026-12-03T10:00:00Z' }], next_cursor: null },
    })
    await screen.findAllByRole('link', { name: /password-12345/ })
    for (const storage of [localStorage, sessionStorage]) {
      expect(storage.length).toBe(0)
      expect(storage.getItem('password')).toBeNull()
      expect(storage.getItem('challenge')).toBeNull()
      expect(storage.getItem('library')).toBeNull()
      expect(storage.getItem('playbackPosition')).toBeNull()
    }
  })
})
