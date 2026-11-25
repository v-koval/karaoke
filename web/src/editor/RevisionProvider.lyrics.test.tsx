import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { settle } from '../test/settle'
import { callsTo, json, stubFetch, type RouteReply } from '../test/fetchRoutes'
import { RevisionProvider, useRevision } from './RevisionProvider'
import { BASS, makeRevision, N1, PRODUCTION, REV1, REV2 } from './testFixtures'

const LIST = `GET /v1/productions/${PRODUCTION}/revisions`
const GET1 = `GET /v1/revisions/${REV1}`
const POST1 = `POST /v1/revisions/${REV1}/children`
const LINE = '219f3c3b-99b0-4970-a1ed-315f1630bb6b'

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

const body = (call: unknown[]) => JSON.parse(String((call[1] as RequestInit).body))
const created = () => json(201, makeRevision({ id: REV2, number: 2, version: 2, parent_id: REV1, base_version: 1 }))
const posts = (m: ReturnType<typeof stubFetch>) => callsTo(m, 'POST', `/v1/revisions/${REV1}/children`)

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'Date'] })
})
afterEach(() => {
  vi.useRealTimers()
})

describe('RevisionProvider lyrics', () => {
  it('exposes the lyrics history and autosaves complete lyrics with the other documents', async () => {
    const { result, fetchMock } = await loaded(baseRoutes({ [POST1]: () => created() }))
    expect(result.current.lyricsHistory!.past).toEqual([])
    let res: ReturnType<typeof result.current.dispatchLyrics> | undefined
    act(() => {
      res = result.current.dispatchLyrics({ type: 'line/text', lineId: LINE, text: 'Пока' })
    })
    expect(res!.error).toBeUndefined()
    expect(result.current.lyrics!.lines[0].text).toBe('Пока')
    expect(result.current.dirty).toBe(true)
    expect(result.current.save.state).toBe('pending')
    await settle(500)
    const sent = body(posts(fetchMock)[0])
    const expected = makeRevision()
    expected.lyrics!.lines[0].text = 'Пока'
    expect(sent.lyrics).toEqual(expected.lyrics)
    expect(sent.score).toEqual(expected.score)
    expect(sent.visualizer).toEqual(expected.visualizer)
    expect(result.current.save.state).toBe('saved')
    expect(result.current.dirty).toBe(false)
  })

  it('saves score and lyrics edits made within one debounce in a single revision', async () => {
    const { result, fetchMock } = await loaded(baseRoutes({ [POST1]: () => created() }))
    act(() => {
      result.current.dispatch({ type: 'note/velocity', trackId: BASS, noteId: N1, velocity: 10 })
      result.current.dispatchLyrics({ type: 'word/text', lineId: LINE, index: 0, text: 'Здравствуй' })
    })
    await settle(500)
    expect(posts(fetchMock)).toHaveLength(1)
    const sent = body(posts(fetchMock)[0])
    expect(sent.score.tracks[0].notes[0].velocity).toBe(10)
    expect(sent.lyrics.lines[0].words[0].text).toBe('Здравствуй')
    expect(sent.lyrics.lines[0].text).toBe('Здравствуй')
  })

  it('reports a refused lyrics edit without marking anything dirty', async () => {
    const { result, fetchMock } = await loaded()
    let res: ReturnType<typeof result.current.dispatchLyrics> | undefined
    act(() => {
      res = result.current.dispatchLyrics({ type: 'line/timing', lineId: LINE, endMs: 4001 })
    })
    expect(res!.applied).toBe(false)
    expect(res!.error).toMatch(/длительност/)
    expect(result.current.dirty).toBe(false)
    await settle(1000)
    expect(posts(fetchMock)).toHaveLength(0)
  })

  it('undoes and redoes lyrics edits through the provider', async () => {
    const { result } = await loaded(baseRoutes({ [POST1]: () => created() }))
    act(() => {
      result.current.dispatchLyrics({ type: 'line/text', lineId: LINE, text: 'A' })
    })
    act(() => {
      result.current.dispatchLyrics({ type: 'history/undo' })
    })
    expect(result.current.lyrics!.lines[0].text).toBe('Привет')
    expect(result.current.lyricsHistory!.future).toHaveLength(1)
    act(() => {
      result.current.dispatchLyrics({ type: 'history/redo' })
    })
    expect(result.current.lyrics!.lines[0].text).toBe('A')
  })

  it('does not send locally invalid lyrics, keeps them visible and reports canonical paths', async () => {
    const bad = makeRevision()
    bad.lyrics!.lines[0].words[0].end_ms = 600 // word outside its line (0–500)
    const { result, fetchMock } = await loaded(baseRoutes({ [GET1]: { status: 200, body: bad } }))
    act(() => {
      result.current.dispatchLyrics({ type: 'line/text', lineId: LINE, text: 'Пока' })
    })
    await settle(500)
    expect(posts(fetchMock)).toHaveLength(0)
    expect(result.current.save.state).toBe('invalid')
    expect(result.current.save.fieldErrors).toContainEqual(
      expect.objectContaining({ document: 'lyrics', path: '$.lines[0].words[0].end_ms' }))
    expect(result.current.lyrics!.lines[0].text).toBe('Пока')
    expect(result.current.dirty).toBe(true)
  })

  it('reloading from the server resets the lyrics history', async () => {
    const { result } = await loaded(baseRoutes({ [POST1]: { status: 409, body: { code: 'version_conflict', message: 'x', current_revision_id: REV1, current_version: 1 } } }))
    act(() => {
      result.current.dispatchLyrics({ type: 'line/text', lineId: LINE, text: 'A' })
    })
    await settle(500)
    expect(result.current.save.state).toBe('conflict')
    await act(async () => {
      await result.current.reloadFromServer()
    })
    expect(result.current.lyrics!.lines[0].text).toBe('Привет')
    expect(result.current.lyricsHistory!.past).toEqual([])
  })
})

describe('RevisionProvider visualizer', () => {
  it('autosaves visualizer changes', async () => {
    const { result, fetchMock } = await loaded(baseRoutes({ [POST1]: () => created() }))
    act(() => result.current.setVisualizer({ ...result.current.visualizer!, theme: 'light', background: '#FAFAFA' }))
    expect(result.current.dirty).toBe(true)
    await settle(500)
    expect(body(posts(fetchMock)[0]).visualizer).toEqual({
      schema_version: 1, theme: 'light', background: '#FAFAFA', foreground: '#FFFFFF', show_wave: true,
    })
  })

  it('blocks the save of an invalid visualizer like an invalid score', async () => {
    const { result, fetchMock } = await loaded(baseRoutes({ [POST1]: () => created() }))
    act(() => result.current.setVisualizer({ ...result.current.visualizer!, foreground: '#FFF' }))
    await settle(500)
    expect(posts(fetchMock)).toHaveLength(0)
    expect(result.current.save.state).toBe('invalid')
    expect(result.current.save.fieldErrors).toEqual([expect.objectContaining({ document: 'visualizer', path: '$.foreground' })])
  })
})

describe('RevisionProvider external pending edits', () => {
  it('counts a registered unsaved edit as dirty and saves it with saveNow', async () => {
    const { result } = await loaded()
    const save = vi.fn(() => Promise.resolve())
    act(() => result.current.registerExternal('metadata', { dirty: true, save }))
    expect(result.current.dirty).toBe(true)
    await act(async () => {
      await result.current.saveNow()
    })
    expect(save).toHaveBeenCalledTimes(1)
    act(() => result.current.registerExternal('metadata', null))
    expect(result.current.dirty).toBe(false)
  })

  it('rejects saveNow when the external save fails', async () => {
    const { result } = await loaded()
    act(() => result.current.registerExternal('metadata', { dirty: true, save: () => Promise.reject(new Error('x')) }))
    let failure: unknown
    await act(async () => {
      await result.current.saveNow().catch((e: unknown) => {
        failure = e
      })
    })
    expect(failure).toBeInstanceOf(Error)
  })
})
