import { describe, expect, it, vi } from 'vitest'
import { ApiError, apiFetch } from './client'

function jsonResponse(status: number, body: unknown): Response {
  return new Response(body === undefined ? null : JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

function lastInit(fetchMock: ReturnType<typeof vi.fn>): RequestInit {
  return fetchMock.mock.calls.at(-1)![1] as RequestInit
}

describe('apiFetch', () => {
  it('sends same-origin credentials and no CSRF header on GET', async () => {
    document.cookie = 'karaoke_csrf=tok-1; path=/'
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse(200, { ok: true }))
    vi.stubGlobal('fetch', fetchMock)

    await expect(apiFetch('/v1/productions')).resolves.toEqual({ ok: true })
    const init = lastInit(fetchMock)
    expect(fetchMock.mock.calls[0][0]).toBe('/v1/productions')
    expect(init.credentials).toBe('same-origin')
    expect(new Headers(init.headers).has('X-CSRF-Token')).toBe(false)
  })

  it('sends JSON content type and the CSRF cookie value on every mutation', async () => {
    document.cookie = 'other=1; path=/'
    document.cookie = 'karaoke_csrf=abc_-DEF%3D; path=/'
    const fetchMock = vi.fn().mockImplementation(() => Promise.resolve(jsonResponse(200, {})))
    vi.stubGlobal('fetch', fetchMock)

    for (const method of ['POST', 'PATCH', 'DELETE', 'put']) {
      await apiFetch('/v1/x', { method, body: JSON.stringify({ a: 1 }) })
      const headers = new Headers(lastInit(fetchMock).headers)
      expect(headers.get('X-CSRF-Token')).toBe('abc_-DEF=')
      expect(headers.get('Content-Type')).toBe('application/json')
    }
  })

  it('omits CSRF when explicitly disabled (login)', async () => {
    document.cookie = 'karaoke_csrf=tok; path=/'
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse(200, {}))
    vi.stubGlobal('fetch', fetchMock)
    await apiFetch('/v1/auth/login', { method: 'POST', body: '{}', csrf: false })
    expect(new Headers(lastInit(fetchMock).headers).has('X-CSRF-Token')).toBe(false)
  })

  it('returns undefined for 204', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(null, { status: 204 })))
    await expect(apiFetch('/v1/auth/logout', { method: 'POST' })).resolves.toBeUndefined()
  })

  it.each([401, 403, 409, 413, 422, 500])('preserves status and code for %i', async (status) => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue(jsonResponse(status, { code: `code_${status}`, message: 'm', fields: [{ path: '$' }] })),
    )
    const err = await apiFetch('/v1/x').catch((e: unknown) => e)
    expect(err).toBeInstanceOf(ApiError)
    expect(err).toMatchObject({ status, code: `code_${status}`, message: 'm', fields: [{ path: '$' }] })
  })

  it('keeps extra problem members such as conflict versions', async () => {
    const body = { code: 'version_conflict', message: 'm', current_revision_id: 'r2', current_version: 7 }
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse(409, body)))
    const err = await apiFetch('/v1/x', { method: 'POST' }).catch((e: unknown) => e)
    expect((err as ApiError).details).toEqual(body)
  })

  it('falls back to http_error when the body is not problem JSON', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response('<html>', { status: 502 })))
    await expect(apiFetch('/v1/x')).rejects.toMatchObject({ status: 502, code: 'http_error' })
  })

  it('maps network failure to status 0 network_error', async () => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('Failed to fetch')))
    await expect(apiFetch('/v1/x')).rejects.toMatchObject({ status: 0, code: 'network_error' })
  })

  it('rethrows aborts unchanged', async () => {
    const abort = new DOMException('aborted', 'AbortError')
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(abort))
    await expect(apiFetch('/v1/x')).rejects.toBe(abort)
  })
})
