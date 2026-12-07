import { describe, expect, expectTypeOf, it, vi } from 'vitest'
import { catalogItem, playerDescriptor } from '../test/participantFixtures'
import { callsTo, stubFetch } from '../test/fetchRoutes'
import { getCatalogPlayer, listCatalog, type CatalogItem, type CatalogResponse, type CatalogSort } from './catalog'

const defaultPath = '/v1/catalog?q=&language=&accompaniment_mode=&sort=newest&limit=24'

describe('catalog API', () => {
  it('always sends normalized defaults and preserves a null next cursor', async () => {
    const body: CatalogResponse = { items: [catalogItem('p1')], next_cursor: null }
    const fetchMock = stubFetch({ [`GET ${defaultPath}`]: { status: 200, body } })

    await expect(listCatalog()).resolves.toEqual(body)
    expect(callsTo(fetchMock, 'GET', '/v1/catalog')[0][0]).toBe(defaultPath)
  })

  it('URL-encodes search, filters, sort, limit and cursor in stable order', async () => {
    const path =
      '/v1/catalog?q=100%25_+%D0%A0%D0%B0%D0%B7&language=en&accompaniment_mode=demucs_no_vocals&sort=artist&limit=12&cursor=cursor+%2F%2B%25'
    const fetchMock = stubFetch({
      [`GET ${path}`]: { status: 200, body: { items: [], next_cursor: 'next' } },
    })

    await listCatalog({
      q: '100%_ Раз',
      language: 'en',
      accompaniment_mode: 'demucs_no_vocals',
      sort: 'artist',
      limit: 12,
      cursor: 'cursor /+%',
    })

    expect(fetchMock.mock.calls[0][0]).toBe(path)
  })

  it.each<CatalogSort>(['newest', 'title', 'artist'])('supports the %s sort', async (sort) => {
    const path = `/v1/catalog?q=&language=&accompaniment_mode=&sort=${sort}&limit=24`
    const fetchMock = stubFetch({ [`GET ${path}`]: { status: 200, body: { items: [], next_cursor: null } } })
    await listCatalog({ sort })
    expect(fetchMock.mock.calls[0][0]).toBe(path)
  })

  it('omits an empty cursor while retaining every required filter', async () => {
    const fetchMock = stubFetch({ [`GET ${defaultPath}`]: { status: 200, body: { items: [], next_cursor: null } } })
    await listCatalog({ cursor: '' })
    expect(fetchMock.mock.calls[0][0]).toBe(defaultPath)
  })

  it('propagates abort signals and AbortError unchanged', async () => {
    const ctrl = new AbortController()
    const fetchMock = vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
      return new Promise<Response>((_resolve, reject) => {
        init?.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
      })
    })
    vi.stubGlobal('fetch', fetchMock)
    const pending = listCatalog({}, ctrl.signal)
    ctrl.abort()
    await expect(pending).rejects.toMatchObject({ name: 'AbortError' })
    expect(fetchMock.mock.calls[0][1]?.signal).toBe(ctrl.signal)
  })

  it('path-encodes production IDs for the player descriptor without exposing staff routes', async () => {
    const descriptor = playerDescriptor()
    const path = '/v1/catalog/production%20%2F%25%3F/player'
    const fetchMock = stubFetch({ [`GET ${path}`]: { status: 200, body: descriptor } })
    await expect(getCatalogPlayer('production /%?')).resolves.toEqual(descriptor)
    expect(fetchMock.mock.calls[0][0]).toBe(path)
  })

  it('types the participant-safe catalog DTO exactly', () => {
    expectTypeOf<keyof CatalogItem>().toEqualTypeOf<
      | 'production_id'
      | 'title'
      | 'artist'
      | 'language'
      | 'duration_ms'
      | 'accompaniment_mode'
      | 'published_at'
      | 'is_favorite'
    >()
    expectTypeOf<CatalogResponse['next_cursor']>().toEqualTypeOf<string | null>()
  })
})
