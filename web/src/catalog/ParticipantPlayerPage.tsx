import { useCallback, useEffect, useRef, useState } from 'react'
import { Link, useParams } from 'react-router-dom'
import { accompanimentLabels } from '../accompaniment'
import { ApiError, isAbort } from '../api/client'
import { getCatalogPlayer, type PlayerDescriptor } from '../api/catalog'
import { recordHistoryOpen } from '../api/library'
import type { SignedUrl } from '../api/productions'
import { useAuth } from '../auth/AuthProvider'
import { formatDuration } from '../format'
import { KaraokePlayerCore, SourceSupersededError } from '../packages/KaraokePlayerCore'
import './catalog.css'

const languageLabels = { ru: 'Русский', en: 'English' } as const

/** A signed URL this close to (or past) its expiry is re-signed before use. */
const URL_EXPIRY_MARGIN_MS = 5_000

type LoadState =
  | { status: 'loading' }
  | { status: 'error'; notFound: boolean }
  // generation changes on every loaded descriptor, so an explicit reload
  // always restarts the core from zero.
  | { status: 'ready'; descriptor: PlayerDescriptor; generation: number }

type DescriptorLoad = { attempt: number; ctrl: AbortController; abortScheduled: boolean }

function isAuthFailure(err: unknown): boolean {
  return err instanceof ApiError && (err.status === 401 || (err.status === 403 && err.code === 'account_disabled'))
}

function abortError(): DOMException {
  return new DOMException('Aborted', 'AbortError')
}

/**
 * /catalog/:productionId — participant playback of the latest published
 * package of a production. Only the descriptor's signed files are used (the
 * video and words, plus the original track and the wave when published);
 * no staff package routes, no package details, no stored playback position.
 * A package published while playing never replaces the current media pair by
 * itself: the viewer loads the new version explicitly, from the beginning.
 */
export function ParticipantPlayerPage() {
  const { productionId = '' } = useParams()
  // Another production is another opening: remounting resets every state,
  // ref and pending request (descriptor, reload, history) by construction.
  return <ParticipantPlayer key={productionId} productionId={productionId} />
}

function ParticipantPlayer({ productionId }: { productionId: string }) {
  const { expire } = useAuth()
  const expireRef = useRef(expire)
  expireRef.current = expire

  const [state, setState] = useState<LoadState>({ status: 'loading' })
  const [attempt, setAttempt] = useState(0)
  const [historyFailed, setHistoryFailed] = useState(false)
  // A newer package exists; versionGone: the current one can no longer be loaded.
  const [updateAvailable, setUpdateAvailable] = useState(false)
  const [versionGone, setVersionGone] = useState(false)
  const [reloading, setReloading] = useState(false)
  const [reloadFailed, setReloadFailed] = useState(false)

  // The loaded descriptor's video URL, handed to the core exactly once.
  const initialVideoRef = useRef<SignedUrl | null>(null)
  // Package and freshest signed words URL of the media pair being played.
  const packageIdRef = useRef('')
  const wordsRef = useRef<SignedUrl | null>(null)
  // The loaded descriptor's original-track URL, handed to the core exactly
  // once, and the freshest signed waves URL.
  const initialOriginalRef = useRef<SignedUrl | null>(null)
  const wavesRef = useRef<SignedUrl | null>(null)
  const generationRef = useRef(0)
  const descriptorLoadRef = useRef<DescriptorLoad | null>(null)
  const reloadCtrlRef = useRef<AbortController | null>(null)
  const mountedRef = useRef(false)
  const historyStartedRef = useRef(false)

  const handleAuthFailure = useCallback((err: unknown): boolean => {
    if (!isAuthFailure(err)) return false
    expireRef.current()
    return true
  }, [])

  const adopt = useCallback((descriptor: PlayerDescriptor) => {
    initialVideoRef.current = descriptor.video
    packageIdRef.current = descriptor.package_id
    wordsRef.current = descriptor.words
    initialOriginalRef.current = descriptor.original ?? null
    wavesRef.current = descriptor.waves ?? null
    generationRef.current += 1
    setUpdateAvailable(false)
    setVersionGone(false)
    setReloadFailed(false)
    setState({ status: 'ready', descriptor, generation: generationRef.current })
  }, [])

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      reloadCtrlRef.current?.abort()
    }
  }, [])

  useEffect(() => {
    let load = descriptorLoadRef.current
    if (!load || load.attempt !== attempt) {
      const ctrl = new AbortController()
      load = { attempt, ctrl, abortScheduled: false }
      descriptorLoadRef.current = load
      setState({ status: 'loading' })
      getCatalogPlayer(productionId, ctrl.signal).then(
        (descriptor) => {
          if (!ctrl.signal.aborted) adopt(descriptor)
        },
        (err: unknown) => {
          if (isAbort(err) || ctrl.signal.aborted) return
          handleAuthFailure(err)
          setState({ status: 'error', notFound: err instanceof ApiError && err.status === 404 })
        },
      )
    }
    const current = load
    current.abortScheduled = false
    return () => {
      // StrictMode re-runs this effect right after the cleanup and keeps the
      // request; only an unmount or a newer attempt aborts it.
      current.abortScheduled = true
      queueMicrotask(() => {
        if (current.abortScheduled) current.ctrl.abort()
      })
    }
  }, [productionId, attempt, adopt, handleAuthFailure])

  // One history UPSERT per opening, independent of the player: its failure
  // only shows a notice. The write is not aborted (that would not undo it);
  // its outcome is ignored once the page is gone.
  useEffect(() => {
    if (historyStartedRef.current) return
    historyStartedRef.current = true
    recordHistoryOpen(productionId).then(
      () => {},
      (err: unknown) => {
        if (!mountedRef.current) return
        if (handleAuthFailure(err)) return
        setHistoryFailed(true)
      },
    )
  }, [productionId, handleAuthFailure])

  // Re-reads the descriptor for the media pair being played: fresh signed URLs
  // of the same package, or SourceSupersededError when a newer package is
  // published (the current video and words are never mixed with it).
  const refreshCurrent = useCallback(
    async (signal?: AbortSignal): Promise<PlayerDescriptor> => {
      try {
        const next = await getCatalogPlayer(productionId, signal)
        if (signal?.aborted) throw abortError()
        if (next.package_id !== packageIdRef.current) {
          setUpdateAvailable(true)
          throw new SourceSupersededError('package_version_changed')
        }
        wordsRef.current = next.words
        wavesRef.current = next.waves ?? null
        return next
      } catch (err) {
        // The core itself expires the session on 401.
        if (err instanceof ApiError && err.status === 403 && err.code === 'account_disabled') expireRef.current()
        throw err
      }
    },
    [productionId],
  )

  // Both loaders read the current media pair from refs, so they stay stable
  // for the page's lifetime; the core restarts them whenever sourceId changes.
  const resolveVideo = useCallback(
    async (signal?: AbortSignal): Promise<SignedUrl> => {
      const initial = initialVideoRef.current
      if (initial) {
        // A run aborted right away (StrictMode) must not use up the initial URL.
        await Promise.resolve()
        if (signal?.aborted) throw abortError()
        initialVideoRef.current = null
        return initial
      }
      return (await refreshCurrent(signal)).video
    },
    [refreshCurrent],
  )

  const loadWords = useCallback(
    async (signal?: AbortSignal): Promise<unknown> => {
      let words = wordsRef.current
      if (!words) throw new Error('words_unavailable')
      const expires = Date.parse(words.expires_at)
      // An expired signed URL cannot succeed (e.g. a retry long after opening).
      if (Number.isFinite(expires) && Date.now() >= expires - URL_EXPIRY_MARGIN_MS) words = (await refreshCurrent(signal)).words
      const response = await fetch(words.url, { credentials: 'omit', signal })
      if (!response.ok) throw new Error('words_unavailable')
      return response.json()
    },
    [refreshCurrent],
  )

  const resolveOriginal = useCallback(
    async (signal?: AbortSignal): Promise<SignedUrl> => {
      const initial = initialOriginalRef.current
      if (initial) {
        // A run aborted right away (StrictMode) must not use up the initial URL.
        await Promise.resolve()
        if (signal?.aborted) throw abortError()
        initialOriginalRef.current = null
        return initial
      }
      const next = await refreshCurrent(signal)
      if (!next.original) throw new Error('original_unavailable')
      return next.original
    },
    [refreshCurrent],
  )

  const loadWaves = useCallback(
    async (signal?: AbortSignal): Promise<unknown> => {
      let waves = wavesRef.current
      if (!waves) throw new Error('waves_unavailable')
      const expires = Date.parse(waves.expires_at)
      // An expired signed URL cannot succeed (e.g. a source restarted long after opening).
      if (Number.isFinite(expires) && Date.now() >= expires - URL_EXPIRY_MARGIN_MS) {
        waves = (await refreshCurrent(signal)).waves ?? null
        if (!waves) throw new Error('waves_unavailable')
      }
      const response = await fetch(waves.url, { credentials: 'omit', signal })
      if (!response.ok) throw new Error('waves_unavailable')
      return response.json()
    },
    [refreshCurrent],
  )

  const onSuperseded = useCallback(() => {
    setUpdateAvailable(true)
    setVersionGone(true)
  }, [])

  const loadNewVersion = () => {
    reloadCtrlRef.current?.abort()
    const ctrl = new AbortController()
    reloadCtrlRef.current = ctrl
    setReloading(true)
    setReloadFailed(false)
    getCatalogPlayer(productionId, ctrl.signal).then(
      (next) => {
        if (ctrl.signal.aborted) return
        setReloading(false)
        adopt(next)
      },
      (err: unknown) => {
        if (isAbort(err) || ctrl.signal.aborted) return
        setReloading(false)
        if (handleAuthFailure(err)) return
        setReloadFailed(true)
      },
    )
  }

  const descriptor = state.status === 'ready' ? state.descriptor : null
  const sourceId = state.status === 'ready' ? `${state.descriptor.package_id}#${state.generation}` : ''

  return (
    <div className="page participant-player-page">
      <p>
        <Link to="/catalog">← Вернуться в каталог</Link>
      </p>
      {state.status === 'loading' && (
        <p className="muted" role="status">
          Загрузка песни…
        </p>
      )}
      {state.status === 'error' && (
        <div role="alert">
          {state.notFound ? 'Песня не найдена.' : 'Не удалось загрузить песню.'}{' '}
          {!state.notFound && (
            <button type="button" onClick={() => setAttempt((n) => n + 1)}>
              Повторить
            </button>
          )}
        </div>
      )}
      {descriptor && (
        <>
          <h1>{descriptor.title}</h1>
          <p className="catalog-artist">{descriptor.artist || 'Исполнитель не указан'}</p>
          <div className="catalog-row-meta" role="group" aria-label="Сведения о песне">
            <span className="badge">{languageLabels[descriptor.language] ?? descriptor.language}</span>
            <span className="badge">{accompanimentLabels[descriptor.accompaniment_mode]}</span>
            <span className="catalog-duration">{formatDuration(descriptor.duration_ms)}</span>
          </div>
          {updateAvailable && (
            <div className="banner" role={versionGone ? 'alert' : 'status'}>
              {versionGone ? (
                <strong>Эта версия больше недоступна — загрузите новую версию</strong>
              ) : (
                <>
                  <strong>Доступна новая версия</strong> Она начнётся с начала.
                </>
              )}{' '}
              <button type="button" onClick={loadNewVersion} disabled={reloading}>
                Загрузить новую версию
              </button>
            </div>
          )}
          {reloading && (
            <p className="muted" role="status">
              Загрузка новой версии…
            </p>
          )}
          {reloadFailed && (
            <p className="field-error" role="alert">
              Не удалось загрузить новую версию. Повторите попытку.
            </p>
          )}
          <KaraokePlayerCore
            sourceId={sourceId}
            resolveVideo={resolveVideo}
            loadWords={loadWords}
            resolveOriginal={descriptor.original ? resolveOriginal : undefined}
            loadWaves={descriptor.waves ? loadWaves : undefined}
            onSuperseded={onSuperseded}
          />
          {historyFailed && (
            <p className="muted" role="status">
              Песня воспроизводится, но историю обновить не удалось.
            </p>
          )}
        </>
      )}
    </div>
  )
}
