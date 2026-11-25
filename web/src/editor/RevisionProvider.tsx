import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { ApiError, isAbort } from '../api/client'
import { createChildRevision, getRevision, listRevisions, type FieldError, type Revision } from '../api/revisions'
import { useOptionalAuth } from '../auth/AuthProvider'
import {
  applyLyricsAction,
  createLyricsHistory,
  validateLyrics,
  validateVisualizer,
  type LyricsAction,
  type LyricsHistory,
  type LyricsResult,
} from './lyricsReducer'
import { createHistory, scoreReducer, validateScore, type ScoreAction, type ScoreHistory } from './scoreReducer'
import type { Lyrics, Score, Visualizer } from './types'

// Loads a production's current revision and autosaves local edits as new
// immutable child revisions (POST /v1/revisions/{id}/children).
//
// Autosave rules:
//   - edits are debounced (500 ms) and saves are serialized: at most one
//     request is in flight; edits made meanwhile are saved afterwards, as a
//     child of the revision that request created, with its version as
//     base_version;
//   - a response never replaces local documents, it only advances the
//     revision ID/version the next save is based on;
//   - 409 (stale_revision/version_conflict) stops autosave for good: local
//     edits are kept, the server's current version is exposed, and only an
//     explicit reload (which discards them) or a local JSON download is
//     offered. Nothing is ever silently overwritten;
//   - a network failure keeps the edits ("offline") and retries on retry()
//     or when the browser reports it is back online;
//   - 422 exposes the server's field errors; 401 expires the session;
//   - every save carries the complete score, lyrics and visualizer; any of
//     them failing local validation blocks the save ('invalid') while the
//     edits stay visible locally.
//
// Score and lyrics keep separate undo histories (dispatch / dispatchLyrics
// with history/undo|redo). Editors with their own save path (production
// metadata) register through registerExternal so `dirty`, saveNow() and the
// navigation guard cover them too.

export type LoadState = 'loading' | 'error' | 'no-revision' | 'ready'
export type SaveState = 'saved' | 'pending' | 'saving' | 'offline' | 'conflict' | 'invalid' | 'error'

export interface SaveStatus {
  state: SaveState
  conflict?: { currentRevisionId: string; currentVersion: number }
  fieldErrors: FieldError[]
}

export interface RevisionRef {
  id: string
  number: number
  version: number
}

/** An unsaved edit kept outside the revision documents (e.g. production metadata). */
export interface ExternalEdit {
  dirty: boolean
  /** Stores the edit; rejects when it could not be stored. */
  save(): Promise<void>
}

export interface RevisionContextValue {
  productionId: string
  load: LoadState
  revision: RevisionRef | null
  history: ScoreHistory | null
  score: Score | null
  lyricsHistory: LyricsHistory | null
  lyrics: Lyrics | null
  visualizer: Visualizer | null
  save: SaveStatus
  /** True while local edits are not yet stored (in a revision or by a registered external editor). */
  dirty: boolean
  dispatch(action: ScoreAction): void
  /** Applies a lyrics edit; a refused edit changes nothing and says why. */
  dispatchLyrics(action: LyricsAction): LyricsResult
  setVisualizer(visualizer: Visualizer): void
  /** Registers (or, with null, removes) an unsaved edit that saveNow() and the leave guard must cover. */
  registerExternal(key: string, edit: ExternalEdit | null): void
  /** The ID of the newest stored revision, read synchronously (e.g. right after saveNow()). */
  latestRevisionId(): string | null
  /**
   * Saves every local edit now, including edits made while a save is in
   * flight, and resolves once all are stored. Rejects with SaveFailedError
   * (conflict, offline, invalid, error) instead of pretending to succeed.
   */
  saveNow(): Promise<void>
  /** Saves now after an offline/error/invalid state; does nothing on conflict. */
  retry(): void
  /** Discards local edits and loads the production's current revision; rejects if that fails. */
  reloadFromServer(): Promise<void>
  /** Downloads the local documents as a UTF-8 JSON file. */
  downloadLocalCopy(): void
}

export class SaveFailedError extends Error {
  constructor(public state: SaveState) {
    super(`save failed: ${state}`)
    this.name = 'SaveFailedError'
  }
}

export const AUTOSAVE_DELAY_MS = 500
export const CHANGE_SUMMARY = 'Автосохранение редактора'

const RevisionContext = createContext<RevisionContextValue | null>(null)

const SAVED: SaveStatus = { state: 'saved', fieldErrors: [] }
const EMPTY_LYRICS: Lyrics = { schema_version: 1, duration_ms: 1, language: 'ru', lines: [] }

function asFieldErrors(fields: unknown): FieldError[] {
  if (!Array.isArray(fields)) return []
  return fields.filter((f): f is FieldError => !!f && typeof f === 'object' && typeof (f as FieldError).message === 'string')
}

export function RevisionProvider({
  productionId,
  debounceMs = AUTOSAVE_DELAY_MS,
  children,
}: {
  productionId: string
  debounceMs?: number
  children: ReactNode
}) {
  const auth = useOptionalAuth()
  const expire = auth?.expire
  const expireRef = useRef(expire)
  expireRef.current = expire

  const [load, setLoad] = useState<LoadState>('loading')
  const [revision, setRevision] = useState<RevisionRef | null>(null)
  const [history, setHistory] = useState<ScoreHistory | null>(null)
  const [lyricsHistory, setLyricsHistory] = useState<LyricsHistory | null>(null)
  const [visualizer, setVisualizer] = useState<Visualizer | null>(null)
  const [save, setSave] = useState<SaveStatus>(SAVED)
  const [docsDirty, setDirty] = useState(false)
  const [externals, setExternals] = useState<Record<string, ExternalEdit>>({})
  const externalsRef = useRef(externals)
  externalsRef.current = externals

  // Mutable autosave machinery; refs so callbacks always see the latest.
  const m = useRef({
    disposed: false,
    revision: null as RevisionRef | null,
    history: null as ScoreHistory | null,
    lyrics: null as LyricsHistory | null,
    visualizer: null as Visualizer | null,
    editSeq: 0,
    savedSeq: 0,
    inFlight: null as AbortController | null,
    timer: null as ReturnType<typeof setTimeout> | null,
    conflict: false,
    /** saveNow() callers waiting for every edit to be stored. */
    waiters: [] as { resolve(): void; reject(err: Error): void }[],
  })

  const settleWaiters = (failure?: SaveState) => {
    const waiters = m.current.waiters.splice(0)
    for (const w of waiters) {
      if (failure) w.reject(new SaveFailedError(failure))
      else w.resolve()
    }
  }

  const clearTimer = () => {
    if (m.current.timer !== null) clearTimeout(m.current.timer)
    m.current.timer = null
  }

  const applyLoaded = useCallback((rev: Revision) => {
    const s = m.current
    s.inFlight?.abort()
    s.inFlight = null
    if (s.timer !== null) clearTimeout(s.timer)
    s.timer = null
    s.revision = { id: rev.id, number: rev.number, version: rev.version }
    s.history = createHistory(rev.score)
    s.lyrics = createLyricsHistory(rev.lyrics)
    s.visualizer = rev.visualizer
    s.editSeq = 0
    s.savedSeq = 0
    s.conflict = false
    setRevision(s.revision)
    setHistory(s.history)
    setLyricsHistory(s.lyrics)
    setVisualizer(rev.visualizer)
    setSave(SAVED)
    setDirty(false)
    setLoad('ready')
  }, [])

  const flushRef = useRef<() => void>(() => {})

  const schedule = useCallback(() => {
    const s = m.current
    if (s.timer !== null) clearTimeout(s.timer)
    s.timer = setTimeout(() => {
      s.timer = null
      flushRef.current()
    }, debounceMs)
  }, [debounceMs])

  flushRef.current = () => {
    const s = m.current
    if (s.disposed || s.conflict || s.inFlight || !s.revision || !s.history || !s.lyrics || !s.visualizer) return
    if (s.editSeq === s.savedSeq) return
    const score = s.history.present
    const lyrics = s.lyrics.present
    const visualizer = s.visualizer
    const local = [...validateScore(score), ...validateLyrics(lyrics), ...validateVisualizer(visualizer)]
    if (local.length > 0) {
      setSave({ state: 'invalid', fieldErrors: local })
      settleWaiters('invalid')
      return
    }
    const seq = s.editSeq
    const base = s.revision
    const ctrl = new AbortController()
    s.inFlight = ctrl
    setSave({ state: 'saving', fieldErrors: [] })
    createChildRevision(
      base.id,
      { base_version: base.version, score, lyrics, visualizer, change_summary: CHANGE_SUMMARY },
      ctrl.signal,
    ).then(
      (rev) => {
        if (s.disposed || s.inFlight !== ctrl) return
        s.inFlight = null
        s.revision = { id: rev.id, number: rev.number, version: rev.version }
        s.savedSeq = seq
        setRevision(s.revision)
        if (s.editSeq !== s.savedSeq) {
          setSave({ state: 'pending', fieldErrors: [] })
          // Someone is waiting (save and exit): save the rest right away.
          if (s.waiters.length > 0) flushRef.current()
          else schedule()
        } else {
          setSave(SAVED)
          setDirty(false)
          settleWaiters()
        }
      },
      (err: unknown) => {
        if (s.disposed || s.inFlight !== ctrl || isAbort(err)) return
        s.inFlight = null
        let failure: SaveState
        if (err instanceof ApiError && err.status === 409) {
          failure = 'conflict'
          s.conflict = true
          const d = err.details
          setSave({
            state: 'conflict',
            fieldErrors: [],
            conflict: {
              currentRevisionId: typeof d.current_revision_id === 'string' ? d.current_revision_id : '',
              currentVersion: typeof d.current_version === 'number' ? d.current_version : 0,
            },
          })
        } else if (err instanceof ApiError && err.status === 0) {
          failure = 'offline'
          setSave({ state: 'offline', fieldErrors: [] })
        } else if (err instanceof ApiError && err.status === 422) {
          failure = 'invalid'
          setSave({ state: 'invalid', fieldErrors: asFieldErrors(err.fields) })
        } else {
          failure = 'error'
          if (err instanceof ApiError && err.status === 401) expireRef.current?.()
          setSave({ state: 'error', fieldErrors: [] })
        }
        settleWaiters(failure)
      },
    )
  }

  // Initial load.
  useEffect(() => {
    const s = m.current
    s.disposed = false
    const ctrl = new AbortController()
    setLoad('loading')
    ;(async () => {
      const items = await listRevisions(productionId, ctrl.signal)
      const current = items.find((r) => r.current)
      if (!current) {
        setLoad('no-revision')
        return
      }
      const rev = await getRevision(current.id, ctrl.signal)
      if (!rev.score || !rev.lyrics || !rev.visualizer) throw new Error('revision without documents')
      if (!ctrl.signal.aborted) applyLoaded(rev)
    })().catch((err: unknown) => {
      if (isAbort(err) || ctrl.signal.aborted) return
      if (err instanceof ApiError && err.status === 401) expireRef.current?.()
      setLoad('error')
    })
    return () => {
      ctrl.abort()
      s.disposed = true
      // Unsent edits go with the editor (the navigation blocker makes sure
      // they were saved or explicitly discarded). An in-flight save is not
      // aborted: it settles on the server; its result is simply ignored.
      if (s.timer !== null) clearTimeout(s.timer)
      s.timer = null
    }
  }, [productionId, applyLoaded])

  /** Records one local edit of any document and schedules the autosave. */
  const edited = useCallback(() => {
    const s = m.current
    s.editSeq++
    setDirty(true)
    if (s.conflict) return
    if (!s.inFlight) setSave({ state: 'pending', fieldErrors: [] })
    schedule()
  }, [schedule])

  const dispatch = useCallback(
    (action: ScoreAction) => {
      const s = m.current
      if (!s.history || s.disposed) return
      const next = scoreReducer(s.history, action)
      if (next === s.history) return
      s.history = next
      setHistory(next)
      edited()
    },
    [edited],
  )

  const dispatchLyrics = useCallback(
    (action: LyricsAction): LyricsResult => {
      const s = m.current
      if (!s.lyrics || s.disposed) {
        return { history: s.lyrics ?? createLyricsHistory(EMPTY_LYRICS), applied: false, error: 'Текст ещё не загружен', warnings: [] }
      }
      const res = applyLyricsAction(s.lyrics, action)
      if (!res.applied) return res
      s.lyrics = res.history
      setLyricsHistory(res.history)
      edited()
      return res
    },
    [edited],
  )

  const setVisualizerDoc = useCallback(
    (next: Visualizer) => {
      const s = m.current
      if (!s.visualizer || s.disposed) return
      if (JSON.stringify(next) === JSON.stringify(s.visualizer)) return
      s.visualizer = next
      setVisualizer(next)
      edited()
    },
    [edited],
  )

  const latestRevisionId = useCallback(() => m.current.revision?.id ?? null, [])

  const registerExternal = useCallback((key: string, edit: ExternalEdit | null) => {
    setExternals((prev) => {
      if (edit === null) {
        if (!(key in prev)) return prev
        const next = { ...prev }
        delete next[key]
        return next
      }
      return { ...prev, [key]: edit }
    })
  }, [])

  const saveDocs = useCallback((): Promise<void> => {
    const s = m.current
    if (s.conflict) return Promise.reject(new SaveFailedError('conflict'))
    if (!s.history || s.editSeq === s.savedSeq) return Promise.resolve()
    const done = new Promise<void>((resolve, reject) => s.waiters.push({ resolve, reject }))
    if (!s.inFlight) {
      clearTimer()
      flushRef.current()
    }
    return done
  }, [])

  const saveNow = useCallback((): Promise<void> => {
    const pending = Object.values(externalsRef.current).filter((e) => e.dirty)
    return Promise.all([saveDocs(), ...pending.map((e) => e.save())]).then(() => undefined)
  }, [saveDocs])

  const retry = useCallback(() => {
    const s = m.current
    if (s.conflict || s.disposed) return
    clearTimer()
    flushRef.current()
  }, [])

  // Retry automatically when the browser comes back online.
  useEffect(() => {
    const onOnline = () => {
      if (m.current.editSeq !== m.current.savedSeq) retry()
    }
    window.addEventListener('online', onOnline)
    return () => window.removeEventListener('online', onOnline)
  }, [retry])

  const reloadFromServer = useCallback(async () => {
    const s = m.current
    const ctrl = new AbortController()
    try {
      let id = save.conflict?.currentRevisionId
      if (!id) {
        const current = (await listRevisions(productionId, ctrl.signal)).find((r) => r.current)
        if (!current) {
          if (!s.disposed) setLoad('no-revision')
          return
        }
        id = current.id
      }
      const rev = await getRevision(id, ctrl.signal)
      if (!s.disposed) applyLoaded(rev)
    } catch (err) {
      if (s.disposed || isAbort(err)) return
      if (err instanceof ApiError && err.status === 401) expireRef.current?.()
      throw err
    }
  }, [applyLoaded, productionId, save.conflict])

  const downloadLocalCopy = useCallback(() => {
    const s = m.current
    if (!s.history) return
    const payload = {
      production_id: productionId,
      base_revision_id: s.revision?.id ?? null,
      base_version: s.revision?.version ?? null,
      exported_at: new Date().toISOString(),
      score: s.history.present,
      lyrics: s.lyrics?.present ?? null,
      visualizer: s.visualizer,
    }
    const blob = new Blob([JSON.stringify(payload, null, 2)], { type: 'application/json;charset=utf-8' })
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = `karaoke-${productionId}-v${s.revision?.version ?? 0}-local.json`
    document.body.appendChild(a)
    a.click()
    a.remove()
    // Revoke after the click has been handled.
    setTimeout(() => URL.revokeObjectURL(url), 0)
  }, [productionId])

  const dirty = docsDirty || Object.values(externals).some((e) => e.dirty)
  const value = useMemo<RevisionContextValue>(
    () => ({
      productionId,
      load,
      revision,
      history,
      score: history?.present ?? null,
      lyricsHistory,
      lyrics: lyricsHistory?.present ?? null,
      visualizer,
      save,
      dirty,
      dispatch,
      dispatchLyrics,
      setVisualizer: setVisualizerDoc,
      registerExternal,
      latestRevisionId,
      saveNow,
      retry,
      reloadFromServer,
      downloadLocalCopy,
    }),
    [productionId, load, revision, history, lyricsHistory, visualizer, save, dirty, dispatch, dispatchLyrics, setVisualizerDoc,
      registerExternal, latestRevisionId, saveNow, retry, reloadFromServer, downloadLocalCopy],
  )
  return <RevisionContext.Provider value={value}>{children}</RevisionContext.Provider>
}

export function useRevision(): RevisionContextValue {
  const ctx = useContext(RevisionContext)
  if (!ctx) throw new Error('useRevision must be used inside RevisionProvider')
  return ctx
}
