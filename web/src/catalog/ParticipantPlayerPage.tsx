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

type LoadState =
  | { status: 'loading' }
  | { status: 'error'; notFound: boolean }
  // generation changes on every loaded descriptor, so an explicit reload
  // always restarts the core from zero.
  | { status: 'ready'; descriptor: PlayerDescriptor; generation: number }

function isAuthFailure(err: unknown): boolean {
  return err instanceof ApiError && (err.status === 401 || (err.status === 403 && err.code === 'account_disabled'))
}

/**
 * /catalog/:productionId — participant playback of the latest published
 * package of a production. Only the descriptor's two signed files are used;
 * no staff package routes, no package details, no stored playback position.
 * A package published while playing never replaces the current media pair by
 * itself: the viewer loads the new version explicitly, from the beginning.
 */
export function ParticipantPlayerPage() {
  const { productionId = '' } = useParams()
  const { expire } = useAuth()
  const expireRef = useRef(expire)
  expireRef.current = expire

  const [state, setState] = useState<LoadState>({ status: 'loading' })
  const [attempt, setAttempt] = useState(0)
  const [historyFailed, setHistoryFailed] = useState(false)
  const [updateAvailable, setUpdateAvailable] = useState(false)
  const [reloading, setReloading] = useState(false)
  const [reloadFailed, setReloadFailed] = useState(false)

  // The loaded descriptor's video URL, handed to the core exactly once.
  const initialVideoRef = useRef<SignedUrl | null>(null)
  // Freshest signed words URL of the current package (re-signed with the video).
  const wordsUrlRef = useRef('')
  const generationRef = useRef(0)
  const reloadCtrlRef = useRef<AbortController | null>(null)
  const mountedRef = useRef(false)
  const recordedRef = useRef<string | null>(null)

  const handleAuthFailure = useCallback((err: unknown): boolean => {
    if (!isAuthFailure(err)) return false
    expireRef.current()
    return true
  }, [])

  const adopt = useCallback((descriptor: PlayerDescriptor) => {
    initialVideoRef.current = descriptor.video
    wordsUrlRef.current = descriptor.words.url
    generationRef.current += 1
    setUpdateAvailable(false)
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
    const ctrl = new AbortController()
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
    return () => ctrl.abort()
  }, [productionId, attempt, adopt, handleAuthFailure])

  // One history UPSERT per opening, independent of the player: its failure
  // only shows a notice. The write is not aborted (it is not undone by that
  // anyway); its outcome is ignored once the page is gone.
  useEffect(() => {
    if (recordedRef.current === productionId) return
    recordedRef.current = productionId
    setHistoryFailed(false)
    recordHistoryOpen(productionId).then(
      () => {},
      (err: unknown) => {
        if (!mountedRef.current || recordedRef.current !== productionId) return
        if (handleAuthFailure(err)) return
        setHistoryFailed(true)
      },
    )
  }, [productionId, handleAuthFailure])

  const descriptor = state.status === 'ready' ? state.descriptor : null
  const packageId = descriptor?.package_id ?? ''
  const sourceId = state.status === 'ready' ? `${state.descriptor.package_id}#${state.generation}` : ''

  const resolveVideo = useCallback(
    async (signal?: AbortSignal): Promise<SignedUrl> => {
      const initial = initialVideoRef.current
      if (initial) {
        // A run aborted right away (StrictMode) must not use up the initial URL.
        await Promise.resolve()
        if (signal?.aborted) throw new DOMException('Aborted', 'AbortError')
        initialVideoRef.current = null
        return initial
      }
      try {
        const next = await getCatalogPlayer(productionId, signal)
        if (next.package_id !== packageId) {
          // Never mix versions: the current video and words stay together.
          if (!signal?.aborted) setUpdateAvailable(true)
          throw new SourceSupersededError('package_version_changed')
        }
        wordsUrlRef.current = next.words.url
        return next.video
      } catch (err) {
        // The core itself expires the session on 401.
        if (err instanceof ApiError && err.status === 403 && err.code === 'account_disabled') expireRef.current()
        throw err
      }
    },
    // sourceId restarts the resolver (and its initial URL) for every loaded descriptor.
    [productionId, packageId, sourceId],
  )

  const loadWords = useCallback(
    async (signal?: AbortSignal): Promise<unknown> => {
      const response = await fetch(wordsUrlRef.current, { credentials: 'omit', signal })
      if (!response.ok) throw new Error('words_unavailable')
      return response.json()
    },
    [sourceId],
  )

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
          <div className="catalog-row-meta" aria-label="Метаданные">
            <span className="badge">{languageLabels[descriptor.language] ?? descriptor.language}</span>
            <span className="badge">{accompanimentLabels[descriptor.accompaniment_mode]}</span>
            <span className="catalog-duration">{formatDuration(descriptor.duration_ms)}</span>
          </div>
          {updateAvailable && (
            <div className="banner" role="status">
              <strong>Доступна новая версия</strong> Текущее воспроизведение продолжится.{' '}
              <button type="button" onClick={loadNewVersion} disabled={reloading}>
                Загрузить новую версию
              </button>
            </div>
          )}
          {reloadFailed && (
            <p className="field-error" role="alert">
              Не удалось загрузить новую версию. Повторите попытку.
            </p>
          )}
          <KaraokePlayerCore sourceId={sourceId} resolveVideo={resolveVideo} loadWords={loadWords} />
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
