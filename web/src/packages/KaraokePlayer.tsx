import { useCallback, useEffect, useState } from 'react'
import { Link, useParams } from 'react-router-dom'
import { ApiError, isAbort } from '../api/client'
import {
  getPackage,
  getPackageFileSignedUrl,
  getPackageWaves,
  getPackageWords,
  ORIGINAL_PATH,
  packageDownloadUrl,
  VIDEO_PATH,
  WAVES_PATH,
  type Package,
} from '../api/packages'
import { accompanimentLabels } from '../accompaniment'
import { useOptionalAuth } from '../auth/AuthProvider'
import { formatDateTime, LANGUAGE_LABELS } from '../productions/labels'
import { KaraokePlayerCore } from './KaraokePlayerCore'
import { formatDuration } from './PackagesPage'
import './player.css'

export { findActiveLine, findActiveWord, parseWords } from './KaraokePlayerCore'

/**
 * Staff karaoke playback of a published package: resolves final.mp4 through
 * the authenticated signed-URL route and words.json through the package file
 * route, and hands both to the shared playback core. The original track and
 * the wave are offered only when the manifest lists their files.
 */
export function KaraokePlayer({ packageId, files }: { packageId: string; files?: readonly string[] }) {
  const resolveVideo = useCallback((signal?: AbortSignal) => getPackageFileSignedUrl(packageId, VIDEO_PATH, signal), [packageId])
  const loadWords = useCallback((signal?: AbortSignal) => getPackageWords(packageId, signal), [packageId])
  const resolveOriginal = useCallback((signal?: AbortSignal) => getPackageFileSignedUrl(packageId, ORIGINAL_PATH, signal), [packageId])
  const loadWaves = useCallback((signal?: AbortSignal) => getPackageWaves(packageId, signal), [packageId])
  return (
    <KaraokePlayerCore
      sourceId={packageId}
      resolveVideo={resolveVideo}
      loadWords={loadWords}
      resolveOriginal={files?.includes(ORIGINAL_PATH) ? resolveOriginal : undefined}
      loadWaves={files?.includes(WAVES_PATH) ? loadWaves : undefined}
    />
  )
}

// ---- page ----

type PageState = { status: 'loading' } | { status: 'error'; message: string } | { status: 'ready'; pkg: Package }

/** /packages/:id — internal staff view of one published package with the karaoke player. */
export function PackagePlayerPage() {
  const { id = '' } = useParams()
  const auth = useOptionalAuth()
  const expire = auth?.expire
  const [state, setState] = useState<PageState>({ status: 'loading' })

  useEffect(() => {
    const ctrl = new AbortController()
    setState({ status: 'loading' })
    getPackage(id, ctrl.signal).then(
      (pkg) => setState({ status: 'ready', pkg }),
      (err: unknown) => {
        if (isAbort(err) || ctrl.signal.aborted) return
        if (err instanceof ApiError && err.status === 401) expire?.()
        const notFound = err instanceof ApiError && (err.status === 404 || err.status === 403)
        setState({ status: 'error', message: notFound ? 'Пакет не найден.' : 'Не удалось загрузить пакет.' })
      },
    )
    return () => ctrl.abort()
  }, [id, expire])

  const manifest = state.status === 'ready' ? state.pkg.manifest : undefined
  return (
    <div className="page package-page">
      <p>
        <Link to="/packages">← Все пакеты</Link>
      </p>
      {state.status === 'loading' && (
        <p className="muted" role="status">
          Загрузка пакета…
        </p>
      )}
      {state.status === 'error' && <p role="alert">{state.message}</p>}
      {state.status === 'ready' && (
        <>
          <h1>{manifest?.title ?? 'Пакет'}</h1>
          <p className="muted package-meta">
            {manifest?.artist || 'Исполнитель не указан'}
            {manifest && ` · ${LANGUAGE_LABELS[manifest.language] ?? manifest.language}`} · Фонограмма{' '}
            {accompanimentLabels[state.pkg.accompaniment_mode]} · Версия {state.pkg.version} · {formatDuration(state.pkg.duration_ms)} · опубликовано{' '}
            {formatDateTime(state.pkg.created_at)}
          </p>
          <KaraokePlayer packageId={state.pkg.id} files={manifest?.files.map((f) => f.path)} />
          <details className="card package-details">
            <summary>Сведения о пакете</summary>
            <ul>
              {manifest?.format_version === 1 && <li>SoundFont {manifest.soundfont.version} ({manifest.soundfont.sha256.slice(0, 12)}…)</li>}
              {manifest &&
                Object.entries(manifest.renderer_versions).map(([k, v]) => (
                  <li key={k}>
                    {k}: {v}
                  </li>
                ))}
              <li>
                <Link to={`/productions/${encodeURIComponent(state.pkg.production_id)}`}>Постановка</Link>
              </li>
            </ul>
          </details>
          <p>
            <a className="button" href={packageDownloadUrl(state.pkg.id)} download>
              Скачать пакет (ZIP)
            </a>
          </p>
        </>
      )}
    </div>
  )
}
