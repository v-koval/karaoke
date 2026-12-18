import { useEffect, useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { ApiError, isAbort } from '../api/client'
import { getProduction, type Production } from '../api/productions'
import { STAFF_ROLES, useOptionalAuth } from '../auth/AuthProvider'
import { JobProgress } from './JobProgress'
import { PublicationPanel } from './PublicationPanel'
import { ReprocessPanel } from './ReprocessPanel'
import { formatDateTime, LANGUAGE_LABELS } from './labels'

// Statuses whose production has a current revision that can be edited.
const EDITABLE = new Set(['needs_editing', 'rendering', 'published'])

/** Production details with live processing progress and a link to the editor. */
export function ProductionPage() {
  const { id = '' } = useParams()
  const auth = useOptionalAuth()
  const expire = auth?.expire
  const [production, setProduction] = useState<Production | null>(null)
  const [error, setError] = useState<string | null>(null)
  // The newest state reported by progress polling. It is kept apart from the
  // initially loaded production; a slower initial response never overwrites
  // a newer polled status (see newestStatus).
  const [live, setLive] = useState<{ status: string; updatedAt?: string; reprocessFailed?: boolean; active?: boolean } | null>(null)
  const [progressKey, setProgressKey] = useState(0)
  const isStaff = auth?.state.status === 'authenticated' && STAFF_ROLES.includes(auth.state.user.role)
  const isAdmin = auth?.state.status === 'authenticated' && auth.state.user.role === 'admin'
  const navigate = useNavigate()

  useEffect(() => {
    const ctrl = new AbortController()
    setProduction(null)
    setLive(null)
    setError(null)
    getProduction(id, ctrl.signal)
      .then(setProduction)
      .catch((err: unknown) => {
        if (isAbort(err) || ctrl.signal.aborted) return
        if (err instanceof ApiError && err.status === 401) expire?.()
        else if (err instanceof ApiError && (err.status === 404 || err.status === 403)) setError('Постановка не найдена.')
        else setError('Не удалось загрузить постановку.')
      })
    return () => ctrl.abort()
  }, [id, expire])

  // The initial read and progress polling race; the newer production state
  // (by updated_at) wins, and polling wins ties and unknown timestamps.
  const status = newestStatus(production, live)
  const reprocessFailed = !!live?.reprocessFailed

  return (
    <div className="page">
      <p>
        <Link to="/productions">← Все постановки</Link>
      </p>
      {error && <p role="alert">{error}</p>}
      {!production && !error && <p className="muted">Загрузка…</p>}
      {production && (
        <>
          <h1>{production.title}</h1>
          <p className="muted">
            {production.artist || 'Исполнитель не указан'} · {LANGUAGE_LABELS[production.language] ?? production.language} ·
            создано {formatDateTime(production.created_at)}
          </p>
          {EDITABLE.has(status) && (
            <p className="card notice" role="note">
              {reprocessFailed
                ? 'Повторная обработка не удалась, текущая версия сохранена. '
                : status === 'needs_editing'
                  ? 'Черновик готов к редактированию. '
                  : ''}
              <Link to={`/productions/${encodeURIComponent(production.id)}/editor`}>Открыть редактор</Link>
            </p>
          )}
          {isAdmin && (
            <PublicationPanel
              key={production.id}
              production={production}
              onChange={setProduction}
              onDeleted={() => navigate('/productions', { replace: true, state: { deleted: production.title } })}
            />
          )}
          {production.source_id && isStaff && (
            <ReprocessPanel key={production.id} active={!!live?.active} published={status === 'published'} productionId={production.id} onStarted={() => setProgressKey((k) => k + 1)} />
          )}
        </>
      )}
      {!error && (
        <JobProgress
          key={progressKey}
          productionId={id}
          onStatus={(s, updatedAt, failed, active) => {
            setLive({ status: s, updatedAt, reprocessFailed: !!failed, active: !!active })
          }}
        />
      )}
    </div>
  )
}

function newestStatus(
  production: Production | null,
  live: { status: string; updatedAt?: string } | null,
): string {
  if (!production) return live?.status ?? ''
  if (!live) return production.status
  const initial = Date.parse(production.updated_at)
  const polled = live.updatedAt ? Date.parse(live.updatedAt) : NaN
  return Number.isFinite(initial) && Number.isFinite(polled) && initial > polled ? production.status : live.status
}
