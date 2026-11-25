import { describe, expect, it } from 'vitest'
import { callsTo, stubFetch } from '../test/fetchRoutes'
import { cancelJob, loadProgress, retryJob, type Job } from './jobs'

const base = {
  revision_id: null, available_at: '', lease_owner: null, lease_expires_at: null, heartbeat_at: null,
  warnings: null, error: null, output: null, completed_at: null, max_attempts: 3, attempts: 1,
}
function job(id: string, kind: string, status: string, progress: number, created: string): Job {
  return { ...base, id, production_id: 'p1', kind, status, progress, created_at: created, updated_at: created }
}
function production(status: string) {
  return { id: 'p1', title: 't', artist: '', language: 'ru', status, created_by: 'u', source_id: 's',
    created_at: '2026-11-25T10:00:00Z', updated_at: '2026-11-25T10:00:00Z' }
}

describe('loadProgress', () => {
  it('combines the production status with the active pipeline job', async () => {
    const fetchMock = stubFetch({
      'GET /v1/productions/p1': { status: 200, body: production('processing') },
      'GET /v1/jobs?production_id=p1': { status: 200, body: { items: [
        job('a', 'ingest', 'succeeded', 100, '2026-11-25T10:00:00Z'),
        job('b', 'separate', 'leased', 40, '2026-11-25T10:01:00Z'),
        job('c', 'render_preview', 'queued', 0, '2026-11-25T10:02:00Z'),
      ] } },
    })
    const snap = await loadProgress('p1')
    expect(snap).toMatchObject({ status: 'processing', progress: 40, canRetry: false, canCancel: true })
    expect(snap.job?.id).toBe('b')
    expect(callsTo(fetchMock, 'GET', '/v1/jobs')).toHaveLength(1)
  })

  it('allows retry of the latest failed pipeline job of a failed production', async () => {
    stubFetch({
      'GET /v1/productions/p1': { status: 200, body: production('failed') },
      'GET /v1/jobs?production_id=p1': { status: 200, body: { items: [
        job('a', 'ingest', 'succeeded', 100, '2026-11-25T10:00:00Z'),
        job('b', 'separate', 'failed', 10, '2026-11-25T10:01:00Z'),
      ] } },
    })
    const snap = await loadProgress('p1')
    expect(snap).toMatchObject({ status: 'failed', canRetry: true, canCancel: false })
    expect(snap.job?.id).toBe('b')
  })

  it('does not offer retry when the production is no longer failed', async () => {
    stubFetch({
      'GET /v1/productions/p1': { status: 200, body: production('uploaded') },
      'GET /v1/jobs?production_id=p1': { status: 200, body: { items: [job('a', 'ingest', 'failed', 0, '2026-11-25T10:00:00Z')] } },
    })
    expect(await loadProgress('p1')).toMatchObject({ canRetry: false })
  })

  it('offers retry of a failed render job and reports 100% when editing is required', async () => {
    stubFetch({
      'GET /v1/productions/p1': { status: 200, body: production('needs_editing') },
      'GET /v1/jobs?production_id=p1': { status: 200, body: { items: [
        job('a', 'transcribe_score', 'succeeded', 100, '2026-11-25T10:00:00Z'),
        job('r', 'render_package', 'failed', 30, '2026-11-25T10:05:00Z'),
      ] } },
    })
    expect(await loadProgress('p1')).toMatchObject({ status: 'needs_editing', progress: 100, canRetry: true })
  })
})

describe('job actions', () => {
  it('posts cancel and retry with CSRF', async () => {
    document.cookie = 'karaoke_csrf=k; path=/'
    const fetchMock = stubFetch({
      'POST /v1/jobs/j%2F1/cancel': { status: 200, body: { id: 'j/1' } },
      'POST /v1/jobs/j1/retry': { status: 200, body: { id: 'j1' } },
    })
    await cancelJob('j/1')
    await retryJob('j1')
    for (const [, init] of fetchMock.mock.calls) {
      expect(new Headers(init!.headers).get('X-CSRF-Token')).toBe('k')
    }
    expect(fetchMock).toHaveBeenCalledTimes(2)
  })
})
