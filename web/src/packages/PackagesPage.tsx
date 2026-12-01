import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import { ApiError, isAbort } from '../api/client'
import { listPackages, type Package } from '../api/packages'
import { accompanimentLabels } from '../accompaniment'
import { listProductions, type Production } from '../api/productions'
import { useOptionalAuth } from '../auth/AuthProvider'
import { formatDateTime } from '../productions/labels'
import './player.css'

interface Row {
  pkg: Package
  production: Production
}

type Load = { status: 'loading' } | { status: 'error' } | { status: 'ready'; rows: Row[] }

export function formatDuration(ms: number): string {
  const total = Math.round(ms / 1000)
  const h = Math.floor(total / 3600)
  const m = Math.floor((total % 3600) / 60)
  const s = String(total % 60).padStart(2, '0')
  return h > 0 ? `${h}:${String(m).padStart(2, '0')}:${s}` : `${m}:${s}`
}

async function loadRows(signal: AbortSignal): Promise<Row[]> {
  // Every production is queried whatever its current status: packages are
  // immutable and outlive later processing (a new source, a failed run).
  const productions = await listProductions(signal)
  const perProduction = await Promise.all(
    productions.map(async (production) => {
      try {
        return (await listPackages(production.id, signal)).map((pkg) => ({ pkg, production }))
      } catch (err) {
        // Deleted or no longer visible since the production list was read.
        if (err instanceof ApiError && err.status === 404) return []
        throw err
      }
    }),
  )
  return perProduction.flat().sort((a, b) => Date.parse(b.pkg.created_at) - Date.parse(a.pkg.created_at))
}

/**
 * /packages — the internal library: published packages of the productions
 * this staff member can see (admins: all). No public catalog features.
 */
export function PackagesPage() {
  const auth = useOptionalAuth()
  const expire = auth?.expire
  const [load, setLoad] = useState<Load>({ status: 'loading' })
  const [attempt, setAttempt] = useState(0)

  useEffect(() => {
    const ctrl = new AbortController()
    setLoad({ status: 'loading' })
    loadRows(ctrl.signal).then(
      (rows) => setLoad({ status: 'ready', rows }),
      (err: unknown) => {
        if (isAbort(err) || ctrl.signal.aborted) return
        if (err instanceof ApiError && err.status === 401) expire?.()
        setLoad({ status: 'error' })
      },
    )
    return () => ctrl.abort()
  }, [attempt, expire])

  return (
    <div className="page">
      <h1>Опубликованные пакеты</h1>
      {load.status === 'loading' && (
        <p className="muted" role="status">
          Загрузка…
        </p>
      )}
      {load.status === 'error' && (
        <div role="alert" className="card">
          <p>Не удалось загрузить пакеты.</p>
          <button type="button" onClick={() => setAttempt((n) => n + 1)}>
            Повторить
          </button>
        </div>
      )}
      {load.status === 'ready' && load.rows.length === 0 && (
        <div className="card empty">
          <p>Опубликованных пакетов пока нет.</p>
          <Link to="/productions">К постановкам</Link>
        </div>
      )}
      {load.status === 'ready' && load.rows.length > 0 && (
        <ul className="production-list package-list">
          {load.rows.map(({ pkg, production }) => (
            <li key={pkg.id} className="card production-item">
              <h2>
                <Link to={`/packages/${encodeURIComponent(pkg.id)}`}>{production.title}</Link>
              </h2>
              <dl>
                <div>
                  <dt>Исполнитель</dt>
                  <dd>{production.artist || '—'}</dd>
                </div>
                <div>
                  <dt>Пакет</dt>
                  <dd>Версия {pkg.version}</dd>
                </div>
                <div>
                  <dt>Фонограмма</dt>
                  <dd>{accompanimentLabels[pkg.accompaniment_mode]}</dd>
                </div>
                <div>
                  <dt>Длительность</dt>
                  <dd>{formatDuration(pkg.duration_ms)}</dd>
                </div>
                <div>
                  <dt>Опубликован</dt>
                  <dd>
                    <time dateTime={pkg.created_at}>{formatDateTime(pkg.created_at)}</time>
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
