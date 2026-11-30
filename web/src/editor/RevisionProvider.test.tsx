import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { AuthProvider, useAuth } from '../auth/AuthProvider'
import { settle } from '../test/settle'
import { callsTo, json, stubFetch, type RouteReply } from '../test/fetchRoutes'
import { RevisionProvider, useRevision } from './RevisionProvider'
import { BASS, DRUMS, makeRevision, N1, N2, PRODUCTION, REV1, REV2, REV3 } from './testFixtures'

const LIST = `GET /v1/productions/${PRODUCTION}/revisions`
const GET1 = `GET /v1/revisions/${REV1}`
const POST1 = `POST /v1/revisions/${REV1}/children`
const POST2 = `POST /v1/revisions/${REV2}/children`

function deferred() {
  let resolve!: (r: Response) => void
  let reject!: (e: unknown) => void
  const promise = new Promise<Response>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

const baseRoutes = (extra: Record<string, RouteReply | RouteReply[]> = {}) => ({
  [LIST]: { status: 200, body: { items: [makeRevision({}, false)] } },
  [GET1]: { status: 200, body: makeRevision() },
  ...extra,
})

function wrapper({ children }: { children: ReactNode }) {
  return <RevisionProvider productionId={PRODUCTION}>{children}</RevisionProvider>
}

async function loaded(routes = baseRoutes()) {
  const fetchMock = stubFetch(routes)
  const hook = renderHook(() => useRevision(), { wrapper })
  await settle()
  return { fetchMock, ...hook }
}

const velocity = (v: number) => ({ type: 'note/velocity' as const, trackId: BASS, noteId: N1, velocity: v })
const body = (call: unknown[]) => JSON.parse(String((call[1] as RequestInit).body))
const created = (over = {}) => json(201, makeRevision({ id: REV2, number: 2, version: 2, parent_id: REV1, base_version: 1, ...over }))

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'Date'] })
})
afterEach(() => {
  vi.useRealTimers()
})

describe('RevisionProvider loading', () => {
  it('loads the current revision through list and get', async () => {
    const { result, fetchMock } = await loaded(baseRoutes({
      [LIST]: { status: 200, body: { items: [makeRevision({ id: REV2, number: 2, version: 4, current: false }, false), makeRevision({}, false)] } },
    }))
    expect(result.current.load).toBe('ready')
    expect(result.current.revision).toEqual({ id: REV1, number: 1, version: 1 })
    expect(result.current.score).toEqual(makeRevision().score)
    expect(callsTo(fetchMock, 'GET', `/v1/revisions/${REV1}`)).toHaveLength(1)
    expect(result.current.save.state).toBe('saved')
  })

  it('reports a production without a current revision', async () => {
    const { result } = await loaded(baseRoutes({ [LIST]: { status: 200, body: { items: [] } } }))
    expect(result.current.load).toBe('no-revision')
  })

  it('reports load errors', async () => {
    const { result } = await loaded(baseRoutes({ [LIST]: { status: 500, body: { code: 'internal_error', message: 'x' } } }))
    expect(result.current.load).toBe('error')
  })
})

describe('RevisionProvider autosave', () => {
  it('debounces 500 ms and sends base_version with every document', async () => {
    const { result, fetchMock } = await loaded(baseRoutes({ [POST1]: () => created() }))
    act(() => result.current.dispatch(velocity(10)))
    await settle(300)
    act(() => result.current.dispatch(velocity(11)))
    await settle(499)
    expect(callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/children`)).toHaveLength(0)
    expect(result.current.save.state).toBe('pending')
    await settle(1)
    const posts = callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/children`)
    expect(posts).toHaveLength(1)
    const sent = body(posts[0])
    const expected = makeRevision()
    expected.score!.tracks[0].notes[0].velocity = 11
    expect(sent).toEqual({
      base_version: 1, score: expected.score, lyrics: expected.lyrics, visualizer: expected.visualizer,
      change_summary: 'Автосохранение редактора',
    })
    expect(result.current.save.state).toBe('saved')
    expect(result.current.revision).toEqual({ id: REV2, number: 2, version: 2 })
  })

  it('keeps edits made while a save is in flight and saves them on the new revision', async () => {
    const first = deferred()
    const { result, fetchMock } = await loaded(baseRoutes({ [POST1]: () => first.promise, [POST2]: () => created({ id: REV3, number: 3, version: 3 }) }))
    act(() => result.current.dispatch(velocity(10)))
    await settle(500)
    expect(result.current.save.state).toBe('saving')
    act(() => result.current.dispatch(velocity(20)))
    await settle(500)
    // Saves are serialized: nothing else is sent while the first is in flight.
    expect(fetchMock.mock.calls.filter((c) => (c[1] as RequestInit | undefined)?.method === 'POST')).toHaveLength(1)
    first.resolve(created())
    await settle()
    expect(result.current.score!.tracks[0].notes[0].velocity).toBe(20)
    expect(result.current.revision!.id).toBe(REV2)
    expect(result.current.save.state).toBe('pending')
    await settle(500)
    const second = callsTo(fetchMock, 'POST', `/v1/revisions/${REV2}/children`)
    expect(second).toHaveLength(1)
    expect(body(second[0]).base_version).toBe(2)
    expect(body(second[0]).score.tracks[0].notes[0].velocity).toBe(20)
    expect(result.current.revision).toEqual({ id: REV3, number: 3, version: 3 })
    expect(result.current.save.state).toBe('saved')
  })

  it('never lets a server response replace newer local edits', async () => {
    const first = deferred()
    const { result } = await loaded(baseRoutes({ [POST1]: () => first.promise, [POST2]: () => created({ id: REV3, version: 3 }) }))
    act(() => result.current.dispatch(velocity(10)))
    await settle(500)
    act(() => result.current.dispatch(velocity(30)))
    first.resolve(created()) // echoes velocity 10
    await settle()
    expect(result.current.score!.tracks[0].notes[0].velocity).toBe(30)
    expect(result.current.history!.past).toHaveLength(2)
  })

  it('keeps local edits on 409 and stops autosaving', async () => {
    const { result, fetchMock } = await loaded(baseRoutes({
      [POST1]: { status: 409, body: { code: 'version_conflict', message: 'x', current_revision_id: REV3, current_version: 5 } },
    }))
    act(() => result.current.dispatch(velocity(10)))
    await settle(500)
    expect(result.current.save.state).toBe('conflict')
    expect(result.current.save.conflict).toEqual({ currentRevisionId: REV3, currentVersion: 5 })
    expect(result.current.score!.tracks[0].notes[0].velocity).toBe(10)
    act(() => result.current.dispatch(velocity(12)))
    await settle(2000)
    expect(callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/children`)).toHaveLength(1)
    expect(result.current.save.state).toBe('conflict')
    act(() => result.current.retry())
    await settle(500)
    expect(callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/children`)).toHaveLength(1)
  })

  it('reloads the current server revision after a conflict on request', async () => {
    const { result } = await loaded(baseRoutes({
      [POST1]: { status: 409, body: { code: 'stale_revision', message: 'x', current_revision_id: REV3, current_version: 5 } },
      [`GET /v1/revisions/${REV3}`]: { status: 200, body: makeRevision({ id: REV3, number: 3, version: 5 }) },
    }))
    act(() => result.current.dispatch(velocity(10)))
    await settle(500)
    await act(async () => {
      await result.current.reloadFromServer()
    })
    expect(result.current.revision).toEqual({ id: REV3, number: 3, version: 5 })
    expect(result.current.score!.tracks[0].notes[0].velocity).toBe(90)
    expect(result.current.history!.past).toEqual([])
    expect(result.current.save.state).toBe('saved')
  })

  it('downloads the local copy as UTF-8 JSON', async () => {
    const { result } = await loaded(baseRoutes({
      [POST1]: { status: 409, body: { code: 'version_conflict', message: 'x', current_revision_id: REV1, current_version: 2 } },
    }))
    const blobs: Blob[] = []
    vi.spyOn(URL, 'createObjectURL').mockImplementation((b) => {
      blobs.push(b as Blob)
      return 'blob:local'
    })
    const revoke = vi.spyOn(URL, 'revokeObjectURL').mockImplementation(() => {})
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
    act(() => result.current.dispatch(velocity(10)))
    await settle(500)
    act(() => result.current.downloadLocalCopy())
    expect(click).toHaveBeenCalled()
    expect(blobs[0].type).toBe('application/json;charset=utf-8')
    const copy = JSON.parse(await blobs[0].text())
    expect(copy).toMatchObject({ production_id: PRODUCTION, base_revision_id: REV1, base_version: 1 })
    expect(copy.score.tracks[0].notes[0].velocity).toBe(10)
    expect(copy.lyrics.lines[0].text).toBe('Привет')
    await settle()
    expect(revoke).toHaveBeenCalledWith('blob:local')
  })

  it('keeps unsaved state offline and retries', async () => {
    const { result, fetchMock } = await loaded(baseRoutes({
      [POST1]: [() => Promise.reject(new TypeError('Failed to fetch')), () => created()],
    }))
    act(() => result.current.dispatch(velocity(10)))
    await settle(500)
    expect(result.current.save.state).toBe('offline')
    expect(result.current.dirty).toBe(true)
    act(() => result.current.retry())
    await settle()
    expect(callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/children`)).toHaveLength(2)
    expect(result.current.save.state).toBe('saved')
    expect(result.current.dirty).toBe(false)
  })

  it('exposes server field errors on 422', async () => {
    const fields = [{ document: 'score', path: '$.tracks[0].notes[0].start_ms', message: 'note outside duration' }]
    const { result } = await loaded(baseRoutes({ [POST1]: { status: 422, body: { code: 'validation_failed', message: 'x', fields } } }))
    act(() => result.current.dispatch(velocity(10)))
    await settle(500)
    expect(result.current.save.state).toBe('invalid')
    expect(result.current.save.fieldErrors).toEqual(fields)
  })

  it('does not send a locally invalid score', async () => {
    const bad = makeRevision()
    bad.score!.tempos = [{ time_ms: 0, bpm: 10 }]
    const { result, fetchMock } = await loaded(baseRoutes({ [GET1]: { status: 200, body: bad } }))
    act(() => result.current.dispatch(velocity(10)))
    await settle(500)
    expect(callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/children`)).toHaveLength(0)
    expect(result.current.save.state).toBe('invalid')
    expect(result.current.save.fieldErrors[0].message).toBe('Темп должен быть от 20 до 400 BPM')
  })

  it('blocks saving an unmute that duplicates an audible MIDI channel', async () => {
    const loadedRevision = makeRevision()
    loadedRevision.score!.tracks[1] = { ...loadedRevision.score!.tracks[1], kind: 'pitched', channel: 1, muted: true }
    const { result, fetchMock } = await loaded(baseRoutes({
      [GET1]: { status: 200, body: loadedRevision },
      [POST1]: () => created(),
    }))
    act(() => result.current.dispatch({ type: 'track/updated', trackId: DRUMS, changes: { muted: false } }))
    await settle(500)

    expect(callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/children`)).toHaveLength(0)
    expect(result.current.save.state).toBe('invalid')
    expect(result.current.save.fieldErrors).toContainEqual({
      document: 'score', path: '$.tracks[1].channel',
      message: 'Несколько включённых дорожек не могут использовать один MIDI-канал',
    })
  })

  it('blocks saving a same-pitch overlap created by quantization', async () => {
    const { result, fetchMock } = await loaded(baseRoutes({ [POST1]: () => created() }))
    act(() => result.current.dispatch({ type: 'note/resized', trackId: BASS, noteId: N1, durationMs: 1 }))
    act(() => result.current.dispatch({ type: 'note/moved', trackId: BASS, noteId: N2, pitch: 48, startMs: 100 }))
    act(() => result.current.dispatch({ type: 'notes/quantized', notes: [{ trackId: BASS, noteId: N2 }] }))
    await settle(500)

    expect(callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/children`)).toHaveLength(0)
    expect(result.current.save.state).toBe('invalid')
    expect(result.current.save.fieldErrors).toContainEqual({
      document: 'score', path: '$.tracks[0].notes[1].start_ms',
      message: 'Ноты одной высоты не должны пересекаться после преобразования в MIDI-тики',
    })
  })

  it('blocks saving a same-pitch collision created by PPQ480 rounding', async () => {
    const loadedRevision = makeRevision()
    loadedRevision.score!.tempos = [{ time_ms: 0, bpm: 20.7 }]
    loadedRevision.score!.tracks = [{
      ...loadedRevision.score!.tracks[0],
      notes: [
        { ...loadedRevision.score!.tracks[0].notes[0], start_ms: 624, duration_ms: 1 },
        { ...loadedRevision.score!.tracks[0].notes[1], pitch: 48, start_ms: 625, duration_ms: 1 },
      ],
    }]
    const { result, fetchMock } = await loaded(baseRoutes({
      [GET1]: { status: 200, body: loadedRevision },
      [POST1]: () => created(),
    }))
    act(() => result.current.dispatch(velocity(10)))
    await settle(500)

    expect(callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/children`)).toHaveLength(0)
    expect(result.current.save.state).toBe('invalid')
    expect(result.current.save.fieldErrors).toContainEqual(expect.objectContaining({ path: '$.tracks[0].notes[1].start_ms' }))
  })

  it('expires the session on 401', async () => {
    stubFetch(baseRoutes({
      'GET /v1/auth/me': { status: 200, body: { id: 'u1', email: 'e@x.ru', role: 'editor' } },
      [POST1]: { status: 401, body: { code: 'unauthorized', message: 'x' } },
    }))
    const { result } = renderHook(() => ({ rev: useRevision(), auth: useAuth() }), {
      wrapper: ({ children }) => (
        <AuthProvider>
          <RevisionProvider productionId={PRODUCTION}>{children}</RevisionProvider>
        </AuthProvider>
      ),
    })
    await settle()
    expect(result.current.auth.state.status).toBe('authenticated')
    act(() => result.current.rev.dispatch(velocity(10)))
    await settle(500)
    expect(result.current.auth.state.status).toBe('anonymous')
  })

  it('lets an in-flight save settle after unmount and drops only unsent edits', async () => {
    const first = deferred()
    const { result, fetchMock, unmount } = await loaded(baseRoutes({ [POST1]: () => first.promise }))
    act(() => result.current.dispatch(velocity(10)))
    await settle(500)
    const init = callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/children`)[0][1] as RequestInit
    act(() => result.current.dispatch(velocity(11)))
    const errors = vi.spyOn(console, 'error')
    unmount()
    expect(init.signal?.aborted).not.toBe(true)
    first.resolve(created())
    await settle(2000)
    // The pending (unsent) edit was discarded with the editor: the navigation
    // blocker is what guarantees it was saved or explicitly discarded first.
    expect(callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/children`)).toHaveLength(1)
    expect(callsTo(fetchMock, 'POST', `/v1/revisions/${REV2}/children`)).toHaveLength(0)
    expect(errors).not.toHaveBeenCalled()
  })
})

describe('RevisionProvider saveNow', () => {
  it('resolves at once when nothing is unsaved', async () => {
    const { result, fetchMock } = await loaded()
    await act(async () => {
      await result.current.saveNow()
    })
    expect(callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/children`)).toHaveLength(0)
  })

  it('saves pending edits immediately without waiting for the debounce', async () => {
    const { result, fetchMock } = await loaded(baseRoutes({ [POST1]: () => created() }))
    act(() => result.current.dispatch(velocity(10)))
    let done = false
    act(() => {
      void result.current.saveNow().then(() => {
        done = true
      })
    })
    await settle()
    expect(callsTo(fetchMock, 'POST', `/v1/revisions/${REV1}/children`)).toHaveLength(1)
    expect(done).toBe(true)
    expect(result.current.dirty).toBe(false)
  })

  it('waits for edits made during an in-flight save to be saved too', async () => {
    const first = deferred()
    const second = deferred()
    const { result, fetchMock } = await loaded(baseRoutes({ [POST1]: () => first.promise, [POST2]: () => second.promise }))
    act(() => result.current.dispatch(velocity(10)))
    await settle(500)
    act(() => result.current.dispatch(velocity(20)))
    let done = false
    act(() => {
      void result.current.saveNow().then(() => {
        done = true
      })
    })
    first.resolve(created())
    await settle()
    expect(done).toBe(false)
    const posts = callsTo(fetchMock, 'POST', `/v1/revisions/${REV2}/children`)
    expect(posts).toHaveLength(1)
    expect(body(posts[0]).score.tracks[0].notes[0].velocity).toBe(20)
    second.resolve(created({ id: REV3, number: 3, version: 3 }))
    await settle()
    expect(done).toBe(true)
  })

  it.each([
    ['conflict', { status: 409, body: { code: 'version_conflict', message: 'x', current_revision_id: REV1, current_version: 2 } }],
    ['invalid', { status: 422, body: { code: 'validation_failed', message: 'x', fields: [] } }],
    ['error', { status: 500, body: { code: 'internal_error', message: 'x' } }],
  ] as const)('rejects on %s instead of pretending to save', async (state, reply) => {
    const { result } = await loaded(baseRoutes({ [POST1]: reply }))
    act(() => result.current.dispatch(velocity(10)))
    let failure: unknown
    act(() => {
      result.current.saveNow().catch((e: unknown) => {
        failure = e
      })
    })
    await settle()
    expect(failure).toBeInstanceOf(Error)
    expect(result.current.save.state).toBe(state)
    expect(result.current.dirty).toBe(true)
  })

  it('rejects offline and when already in conflict', async () => {
    const { result } = await loaded(baseRoutes({
      [POST1]: [() => Promise.reject(new TypeError('offline')), { status: 409, body: { code: 'version_conflict', message: 'x', current_revision_id: REV1, current_version: 2 } }],
    }))
    act(() => result.current.dispatch(velocity(10)))
    const failures: unknown[] = []
    act(() => {
      result.current.saveNow().catch((e: unknown) => failures.push(e))
    })
    await settle()
    expect(result.current.save.state).toBe('offline')
    act(() => result.current.retry())
    await settle()
    expect(result.current.save.state).toBe('conflict')
    act(() => {
      result.current.saveNow().catch((e: unknown) => failures.push(e))
    })
    await settle()
    expect(failures.map((f) => (f as { state: string }).state)).toEqual(['offline', 'conflict'])
  })
})
