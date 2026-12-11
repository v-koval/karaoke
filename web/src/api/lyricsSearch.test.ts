import { afterEach, describe, expect, it, vi } from 'vitest'
import { stubFetch } from '../test/fetchRoutes'
import { ApiError } from './client'
import { lyricsSearchEnabled, searchLyrics } from './lyricsSearch'

const P = '0b8f8c3e-6a7d-4f1e-9a2b-3c4d5e6f7a8b'
afterEach(() => vi.unstubAllGlobals())

describe('lyricsSearch API', () => {
  it('reads the status', async () => {
    stubFetch({ 'GET /v1/lyrics-search/status': { status: 200, body: { enabled: true } } })
    expect(await lyricsSearchEnabled()).toBe(true)
  })

  it('passes the duration hint and returns the candidates', async () => {
    const c = { track: 'T', artist: 'A', album: '', duration_ms: 1000, plain_lyrics: 'x' }
    const fetchMock = stubFetch({ [`GET /v1/productions/${P}/lyrics-search`]: { status: 200, body: { candidates: [c] } } })
    expect(await searchLyrics(P, 180000)).toEqual([c])
    expect(String(fetchMock.mock.calls[0][0])).toBe(`/v1/productions/${P}/lyrics-search?duration_ms=180000`)
  })

  it('omits a zero duration and tolerates a missing list', async () => {
    const fetchMock = stubFetch({ [`GET /v1/productions/${P}/lyrics-search`]: { status: 200, body: {} } })
    expect(await searchLyrics(P, 0)).toEqual([])
    expect(String(fetchMock.mock.calls[0][0])).toBe(`/v1/productions/${P}/lyrics-search`)
  })

  it('surfaces API errors', async () => {
    stubFetch({ [`GET /v1/productions/${P}/lyrics-search`]: { status: 502, body: { code: 'lyrics_search_unavailable', message: 'x' } } })
    await expect(searchLyrics(P, 0)).rejects.toBeInstanceOf(ApiError)
  })
})
