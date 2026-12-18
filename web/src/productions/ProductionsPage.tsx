import { useEffect, useState } from 'react'
import { Link, useLocation } from 'react-router-dom'
import { ApiError, isAbort } from '../api/client'
import { listProductions, type Production } from '../api/productions'
import { useOptionalAuth } from '../auth/AuthProvider'
import { formatDateTime, LANGUAGE_LABELS, statusLabel } from './labels'

type Load = { status: 'loading' } | { status: 'error' } | { status: 'ready'; items: Production[] }

/** Lists the caller's productions (admins see all; the API decides). */
export function ProductionsPage() {
  const auth = useOptionalAuth()
  const expire = auth?.expire
  const [load, setLoad] = useState<Load>({ status: 'loading' })
  const [attempt, setAttempt] = useState(0)
  // Set by the production page after an admin deleted a production.
  const deleted = (useLocation().state as { deleted?: unknown } | null)?.deleted

  useEffect(() => {
    const ctrl = new AbortController()
    setLoad({ status: 'loading' })
    listProductions(ctrl.signal)
      .then((items) => setLoad({ status: 'ready', items }))
      .catch((err: unknown) => {
        if (isAbort(err) || ctrl.signal.aborted) return
        if (err instanceof ApiError && err.status === 401) expire?.()
        setLoad({ status: 'error' })
      })
    return () => ctrl.abort()
  }, [attempt, expire])

  return (
    <div className="page">
      <div className="page-header">
        <h1>Постановки</h1>
        <Link className="button primary" to="/productions/new">
          Загрузить исходник
        </Link>
      </div>
      {typeof deleted === 'string' && (
        <p role="status" className="card notice">
          Постановка «{deleted}» удалена.
        </p>
      )}
      {load.status === 'loading' && (
        <p className="muted" role="status">
          Загрузка…
        </p>
      )}
      {load.status === 'error' && (
        <div role="alert" className="card">
          <p>Не удалось загрузить список постановок.</p>
          <button type="button" onClick={() => setAttempt((n) => n + 1)}>
            Повторить
          </button>
        </div>
      )}
      {load.status === 'ready' && load.items.length === 0 && (
        <div className="card empty">
          <p>Постановок пока нет.</p>
          <Link to="/productions/new">Загрузить исходник</Link>
        </div>
      )}
      {load.status === 'ready' && load.items.length > 0 && (
        <ul className="production-list">
          {load.items.map((p) => (
            <li key={p.id} className="card production-item">
              <h2>
                <Link to={`/productions/${encodeURIComponent(p.id)}`}>{p.title}</Link>
              </h2>
              <dl>
                <div>
                  <dt>Исполнитель</dt>
                  <dd>{p.artist || '—'}</dd>
                </div>
                <div>
                  <dt>Язык</dt>
                  <dd>{LANGUAGE_LABELS[p.language] ?? p.language}</dd>
                </div>
                <div>
                  <dt>Статус</dt>
                  <dd>
                    {p.unpublished_at ? (
                      <span className="badge status-unpublished">Снята с публикации</span>
                    ) : (
                      <span className={`badge status-${p.status}`}>{statusLabel(p.status)}</span>
                    )}
                  </dd>
                </div>
                <div>
                  <dt>Обновлено</dt>
                  <dd>
                    <time dateTime={p.updated_at}>{formatDateTime(p.updated_at)}</time>
                  </dd>
                </div>
              </dl>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}
