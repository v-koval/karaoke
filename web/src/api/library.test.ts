import { beforeEach, describe, expect, expectTypeOf, it } from 'vitest'
import { catalogItem } from '../test/participantFixtures'
import { callsTo, stubFetch } from '../test/fetchRoutes'
import {
  addFavorite,
  clearHistory,
  deleteHistoryEntry,
  listFavorites,
  listHistory,
  recordHistoryOpen,
  removeFavorite,
  type FavoriteList,
  type HistoryItem,
  type HistoryList,
  type HistoryOpen,
} from './library'

const historyItem: HistoryItem = { ...catalogItem('p1'), last_opened_at: '2026-12-03T10:05:00Z' }

beforeEach(() => {
  document.cookie = 'karaoke_csrf=csrf-123; path=/'
})

describe('library API', () => {
  it('lists only participant-safe favorites with a nullable cursor', async () => {
    const body: FavoriteList = { items: [catalogItem('p1', { is_favorite: true })], next_cursor: null }
    const fetchMock = stubFetch({ 'GET /v1/favorites': { status: 200, body } })
    await expect(listFavorites()).resolves.toEqual(body)
    const [, init] = callsTo(fetchMock, 'GET', '/v1/favorites')[0]
    expect(init?.body).toBeUndefined()
  })

  it('adds and removes favorites with encoded IDs, empty bodies and shared CSRF', async () => {
    const fetchMock = stubFetch({
      'PUT /v1/favorites/production%20%2F%25%3F': { status: 201 },
      'DELETE /v1/favorites/production%20%2F%25%3F': { status: 204 },
    })

    await addFavorite('production /%?')
    await removeFavorite('production /%?')

    for (const method of ['PUT', 'DELETE']) {
      const [, init] = callsTo(fetchMock, method, '/v1/favorites/production%20%2F%25%3F')[0]
      expect(init?.body).toBeUndefined()
      expect(new Headers(init?.headers).get('X-CSRF-Token')).toBe('csrf-123')
    }
  })

  it('lists typed history without package, storage or playback-position fields', async () => {
    const body: HistoryList = { items: [historyItem], next_cursor: null }
    stubFetch({ 'GET /v1/history': { status: 200, body } })
    await expect(listHistory()).resolves.toEqual(body)
    expectTypeOf<keyof HistoryItem>().toEqualTypeOf<
      | 'production_id'
      | 'title'
      | 'artist'
      | 'language'
      | 'duration_ms'
      | 'accompaniment_mode'
      | 'published_at'
      | 'is_favorite'
      | 'last_opened_at'
    >()
    expectTypeOf<HistoryItem>().not.toHaveProperty('package_id')
    expectTypeOf<HistoryItem>().not.toHaveProperty('position_ms')
    expectTypeOf<HistoryItem>().not.toHaveProperty('video')
    expectTypeOf<HistoryItem>().not.toHaveProperty('words')
  })

  it('encodes optional favorite and history cursor/limit queries and preserves non-null cursors', async () => {
    const favoriteBody: FavoriteList = { items: [], next_cursor: 'favorite-next' }
    const historyBody: HistoryList = { items: [], next_cursor: 'history-next' }
    const favoritePath = '/v1/favorites?limit=12&cursor=cursor+%2F%2B%25'
    const historyPath = '/v1/history?limit=6&cursor=history-next'
    const fetchMock = stubFetch({
      [`GET ${favoritePath}`]: { status: 200, body: favoriteBody },
      [`GET ${historyPath}`]: { status: 200, body: historyBody },
    })

    await expect(listFavorites({ limit: 12, cursor: 'cursor /+%' })).resolves.toEqual(favoriteBody)
    await expect(listHistory({ limit: 6, cursor: 'history-next' })).resolves.toEqual(historyBody)
    expect(fetchMock.mock.calls.map(([url]) => url)).toEqual([favoritePath, historyPath])
  })

  it('records an open with an empty POST body and returns only ID and timestamp', async () => {
    const body: HistoryOpen = { production_id: 'production /%?', last_opened_at: '2026-12-03T10:05:00Z' }
    const fetchMock = stubFetch({ 'POST /v1/history/production%20%2F%25%3F': { status: 200, body } })
    await expect(recordHistoryOpen('production /%?')).resolves.toEqual(body)
    const [, init] = callsTo(fetchMock, 'POST', '/v1/history/production%20%2F%25%3F')[0]
    expect(init?.body).toBeUndefined()
    expect(new Headers(init?.headers).get('X-CSRF-Token')).toBe('csrf-123')
  })

  it('deletes one history entry and clears all history through distinct empty-body routes', async () => {
    const fetchMock = stubFetch({
      'DELETE /v1/history/production%20%2F%25%3F': { status: 204 },
      'DELETE /v1/history': { status: 204 },
    })

    await deleteHistoryEntry('production /%?')
    await clearHistory()

    const [one, all] = callsTo(fetchMock, 'DELETE', '/v1/history/production%20%2F%25%3F').concat(
      callsTo(fetchMock, 'DELETE', '/v1/history'),
    )
    for (const [, init] of [one, all]) {
      expect(init?.body).toBeUndefined()
      expect(new Headers(init?.headers).get('X-CSRF-Token')).toBe('csrf-123')
    }
    expect(callsTo(fetchMock, 'DELETE', '/v1/favorites/production%20%2F%25%3F')).toHaveLength(0)
  })
})
