import { useEffect, useState } from 'react'
import { Link, useParams } from 'react-router-dom'
import { ApiError, isAbort } from '../api/client'
import { getProduction, type Production } from '../api/productions'
import { useOptionalAuth } from '../auth/AuthProvider'
import { JobProgress } from './JobProgress'
import { formatDateTime, LANGUAGE_LABELS } from './labels'

/** Production details with live processing progress. The editor is a later task. */
export function ProductionPage() {
  const { id = '' } = useParams()
  const auth = useOptionalAuth()
  const expire = auth?.expire
  const [production, setProduction] = useState<Production | null>(null)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    const ctrl = new AbortController()
    setProduction(null)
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
          {production.status === 'needs_editing' && (
            <p className="card notice" role="note">
              Черновик готов к редактированию. Редактор партитуры и текста пока недоступен в этой версии.
            </p>
          )}
        </>
      )}
      {!error && <JobProgress productionId={id} />}
    </div>
  )
}
