import { beforeEach, describe, expect, it, vi } from 'vitest'
import { FakeXHR } from '../test/fakeXhr'
import { ApiError } from './client'
import { putSource, type UploadTicket } from './productions'

const ticket: UploadTicket = {
  production_id: 'p1',
  key: 'sources/p1/u1',
  method: 'PUT',
  url: 'http://s3.local/bucket/sources/p1/u1?X-Amz-Signature=sig',
  headers: { 'Content-Type': 'audio/mpeg', 'Content-Length': '5' },
  expires_at: '2026-11-25T12:00:00Z',
}

describe('putSource', () => {
  beforeEach(() => {
    FakeXHR.reset()
    vi.stubGlobal('XMLHttpRequest', FakeXHR)
  })

  it('PUTs the file with only browser-settable signed headers and reports progress', async () => {
    const file = new File(['abcde'], 'song.mp3', { type: 'audio/mpeg' })
    const progress: number[] = []
    const done = putSource(ticket, file, { onProgress: (p) => progress.push(p) })
    const xhr = FakeXHR.last()
    expect(xhr.method).toBe('PUT')
    expect(xhr.url).toBe(ticket.url)
    expect(xhr.headers).toEqual({ 'Content-Type': 'audio/mpeg' })
    expect(xhr.body).toBe(file)
    xhr.progress(2, 5)
    xhr.progress(5, 5)
    xhr.respond(200)
    await expect(done).resolves.toBeUndefined()
    expect(progress).toEqual([40, 100])
  })

  it('rejects with ApiError on storage rejection', async () => {
    const done = putSource(ticket, new File(['x'], 'a.mp3'))
    FakeXHR.last().respond(403)
    const err = await done.catch((e: unknown) => e)
    expect(err).toBeInstanceOf(ApiError)
    expect(err).toMatchObject({ status: 403, code: 'storage_rejected' })
  })

  it('rejects with network_error when the connection fails', async () => {
    const done = putSource(ticket, new File(['x'], 'a.mp3'))
    FakeXHR.last().fail()
    await expect(done).rejects.toMatchObject({ status: 0, code: 'network_error' })
  })

  it('aborts the request when the signal fires', async () => {
    const ctrl = new AbortController()
    const done = putSource(ticket, new File(['x'], 'a.mp3'), { signal: ctrl.signal })
    ctrl.abort()
    expect(FakeXHR.last().aborted).toBe(true)
    await expect(done).rejects.toMatchObject({ name: 'AbortError' })
  })
})
