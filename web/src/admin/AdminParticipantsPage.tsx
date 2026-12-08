import { useCallback, useEffect, useRef, useState } from 'react'
import { isAbort } from '../api/client'
import { listParticipants, setParticipantActive, type ParticipantAccount } from '../api/participants'
import { useAuth } from '../auth/AuthProvider'
import { adminErrorMessage, isSessionGone, ParticipantResetDialog } from './ParticipantResetDialog'
import './admin.css'

type Load =
  | { status: 'loading' }
  | { status: 'error'; message: string }
  | { status: 'ready'; items: ParticipantAccount[] }

/**
 * Participant administration: email, active state, forced password change
 * and creation date only. Enabling and disabling change a row only after the
 * server confirmed it; one operation per participant at a time.
 */
export function AdminParticipantsPage() {
  const { expire } = useAuth()
  const [load, setLoad] = useState<Load>({ status: 'loading' })
  const [attempt, setAttempt] = useState(0)
  const [pending, setPending] = useState<ReadonlySet<string>>(new Set())
  const pendingRef = useRef(new Set<string>())
  const [actionError, setActionError] = useState<string | null>(null)
  const [resetTarget, setResetTarget] = useState<ParticipantAccount | null>(null)
  const mounted = useRef(true)

  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
    }
  }, [])

  useEffect(() => {
    const ctrl = new AbortController()
    setLoad({ status: 'loading' })
    listParticipants(ctrl.signal).then(
      (list) => setLoad({ status: 'ready', items: list.items }),
      (err) => {
        if (isAbort(err) || ctrl.signal.aborted) return
        if (isSessionGone(err)) {
          expire()
          return
        }
        setLoad({ status: 'error', message: adminErrorMessage(err, 'Не удалось загрузить участников.') })
      },
    )
    return () => ctrl.abort()
  }, [attempt, expire])

  const updateRow = useCallback((id: string, change: Partial<ParticipantAccount>) => {
    setLoad((current) =>
      current.status === 'ready'
        ? { ...current, items: current.items.map((row) => (row.id === id ? { ...row, ...change } : row)) }
        : current,
    )
  }, [])

  const setRowPending = (id: string, on: boolean) => {
    if (on) pendingRef.current.add(id)
    else pendingRef.current.delete(id)
    setPending(new Set(pendingRef.current))
  }

  const toggleActive = async (row: ParticipantAccount) => {
    if (pendingRef.current.has(row.id)) return
    const active = !row.active
    setActionError(null)
    setRowPending(row.id, true)
    try {
      await setParticipantActive(row.id, active)
      if (!mounted.current) return
      updateRow(row.id, { active })
    } catch (err) {
      if (!mounted.current || isAbort(err)) return
      if (isSessionGone(err)) {
        expire()
        return
      }
      setActionError(adminErrorMessage(err, 'Не удалось изменить состояние участника. Повторите попытку.'))
    } finally {
      if (mounted.current) setRowPending(row.id, false)
    }
  }

  return (
    <div className="page admin-page">
      <div className="page-header">
        <h1>Участники</h1>
      </div>
      <p className="muted">
        Отключение завершает сеансы участника и запрещает вход; избранное и история сохраняются. Сброс задаёт
        временный пароль, который нужно передать участнику лично.
      </p>
      {load.status === 'loading' && (
        <p className="muted" role="status">
          Загрузка участников…
        </p>
      )}
      {load.status === 'error' && (
        <div role="alert" className="card">
          <p>{load.message}</p>
          <button type="button" onClick={() => setAttempt((n) => n + 1)}>
            Повторить
          </button>
        </div>
      )}
      {actionError && (
        <p role="alert" className="banner">
          {actionError}
        </p>
      )}
      {load.status === 'ready' && load.items.length === 0 && (
        <div className="card empty">
          <p>Участников пока нет.</p>
        </div>
      )}
      {load.status === 'ready' && load.items.length > 0 && (
        <div className="admin-table-wrap">
          <table className="admin-table">
            <thead>
              <tr>
                <th scope="col">Электронная почта</th>
                <th scope="col">Состояние</th>
                <th scope="col">Смена пароля</th>
                <th scope="col">Создан</th>
                <th scope="col">Действия</th>
              </tr>
            </thead>
            <tbody>
              {load.items.map((row) => {
                const busy = pending.has(row.id)
                return (
                  <tr key={row.id}>
                    <th scope="row" className="admin-email">
                      {row.email}
                    </th>
                    <td>
                      <span className={row.active ? 'admin-state' : 'admin-state admin-state-off'}>
                        {row.active ? 'Активен' : 'Отключён'}
                      </span>
                    </td>
                    <td>{row.must_change_password ? 'Требуется' : 'Не требуется'}</td>
                    <td>
                      <time dateTime={row.created_at}>{new Date(row.created_at).toLocaleString('ru-RU')}</time>
                    </td>
                    <td className="admin-actions">
                      <button
                        type="button"
                        className={row.active ? 'danger' : undefined}
                        disabled={busy}
                        onClick={() => void toggleActive(row)}
                      >
                        {busy ? (row.active ? 'Отключение…' : 'Включение…') : row.active ? 'Отключить' : 'Включить'}
                      </button>
                      <button type="button" disabled={busy} onClick={() => setResetTarget(row)}>
                        Сбросить пароль
                      </button>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      )}
      {resetTarget && (
        <ParticipantResetDialog
          account={resetTarget}
          onClose={() => setResetTarget(null)}
          onReset={(id) => updateRow(id, { must_change_password: true })}
        />
      )}
    </div>
  )
}
