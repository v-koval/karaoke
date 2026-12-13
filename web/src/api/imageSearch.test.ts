import { afterEach, describe, expect, it, vi } from 'vitest'
import { callsTo, stubFetch } from '../test/fetchRoutes'
import { ApiError } from './client'
import { imageSearchEnabled, pickBackground, searchBackgrounds } from './imageSearch'

const P = '0b8f8c3e-6a7d-4f1e-9a2b-3c4d5e6f7a8b'
const SEARCH = `/v1/productions/${P}/background-search`
const PICK = `/v1/productions/${P}/background-pick`
afterEach(() => vi.unstubAllGlobals())

const candidate = {
  token: 't1', source: 'deezer', thumbnail: 'data:image/jpeg;base64,AAAA', width: 1000, height: 1000,
  title: 'Album', credit: '', license: '', landing_url: 'https://www.deezer.com/album/1',
}

describe('imageSearch API', () => {
  it('reads the status', async () => {
    stubFetch({ 'GET /v1/image-search/status': { status: 200, body: { enabled: true } } })
    expect(await imageSearchEnabled()).toBe(true)
  })

  it('treats a malformed status as disabled', async () => {
    stubFetch({ 'GET /v1/image-search/status': { status: 200, body: { enabled: 'yes' } } })
    expect(await imageSearchEnabled()).toBe(false)
  })

  it('posts an empty body to search and returns both groups', async () => {
    const fetchMock = stubFetch({ [`POST ${SEARCH}`]: { status: 200, body: { album: [candidate], by_title: [] } } })
    expect(await searchBackgrounds(P)).toEqual({ album: [candidate], by_title: [] })
    const [call] = callsTo(fetchMock, 'POST', SEARCH)
    expect(JSON.parse(String((call[1] as RequestInit).body))).toEqual({})
  })

  it('tolerates missing groups', async () => {
    stubFetch({ [`POST ${SEARCH}`]: { status: 200, body: {} } })
    expect(await searchBackgrounds(P)).toEqual({ album: [], by_title: [] })
  })

  it('posts the token to pick and returns the cover with its source', async () => {
    const result = {
      cover: { id: 'c1', production_id: P, mime: 'image/jpeg', size_bytes: 1, sha256: 'x', width: 1, height: 1, created_at: '' },
      created: true,
      source: { source: 'deezer', title: 'Album', credit: '', license: '', landing_url: '' },
    }
    const fetchMock = stubFetch({ [`POST ${PICK}`]: { status: 201, body: result } })
    expect(await pickBackground(P, 'tok')).toEqual(result)
    const [call] = callsTo(fetchMock, 'POST', PICK)
    expect(JSON.parse(String((call[1] as RequestInit).body))).toEqual({ token: 'tok' })
  })

  it('surfaces API errors with their codes', async () => {
    stubFetch({
      [`POST ${SEARCH}`]: { status: 502, body: { code: 'image_search_unavailable', message: 'x' } },
      [`POST ${PICK}`]: { status: 400, body: { code: 'invalid_token', message: 'x' } },
    })
    await expect(searchBackgrounds(P)).rejects.toMatchObject({ status: 502, code: 'image_search_unavailable' })
    const err = await pickBackground(P, 'bad').catch((e: unknown) => e)
    expect(err).toBeInstanceOf(ApiError)
    expect(err).toMatchObject({ status: 400, code: 'invalid_token' })
  })
})
