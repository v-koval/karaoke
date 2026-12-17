import { useCallback, useEffect, useId, useRef, useState, type MouseEvent } from 'react'
import { isAbort } from '../api/client'
import { listParticipants, setParticipantActive, type ParticipantAccount } from '../api/participants'
import { useAuth } from '../auth/AuthProvider'
import { adminErrorMessage, isGone, isSessionGone } from './errors'
import { ParticipantCreateDialog } from './ParticipantCreateDialog'
import { ParticipantResetDialog } from './ParticipantResetDialog'
import './admin.css'

type Load =
  | { status: 'loading' }
  | { status: 'error'; message: string }
  | { status: 'ready'; items: ParticipantAccount[] }

type ResetTarget = { account: ParticipantAccount; trigger: HTMLElement }

/**
 * Participant administration: adding a participant by email, then email,
 * active state, forced password change and creation date only. Enabling and disabling change a row only after the
 * server confirmed it; one operation per participant at a time. A participant
 * the server no longer knows (404) is removed from the list.
 */
export function AdminParticipantsPage() {
  const ids = useId()
  const { expire } = useAuth()
  const [load, setLoad] = useState<Load>({ status: 'loading' })
  const [attempt, setAttempt] = useState(0)
  const [pending, setPending] = useState<ReadonlySet<string>>(new Set())
  const pendingRef = useRef(new Set<string>())
  const [actionError, setActionError] = useState<string | null>(null)
  const [announcement, setAnnouncement] = useState('')
  const [resetTarget, setResetTarget] = useState<ResetTarget | null>(null)
  const [creating, setCreating] = useState(false)
  const addRef = useRef<HTMLButtonElement>(null)
  const headingRef = useRef<HTMLHeadingElement>(null)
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

  const removeRow = useCallback((id: string) => {
    setLoad((current) =>
      current.status === 'ready' ? { ...current, items: current.items.filter((row) => row.id !== id) } : current,
    )
  }, [])

  const setRowPending = (id: string, on: boolean) => {
    if (on) pendingRef.current.add(id)
    else pendingRef.current.delete(id)
    setPending(new Set(pendingRef.current))
  }

  const toggleActive = async (row: ParticipantAccount) => {
    // aria-disabled keeps focus on the button; this guard blocks duplicates.
    if (pendingRef.current.has(row.id)) return
    const active = !row.active
    setActionError(null)
    setAnnouncement('')
    setRowPending(row.id, true)
    try {
      await setParticipantActive(row.id, active)
      if (!mounted.current) return
      updateRow(row.id, { active })
      setAnnouncement(`${row.email} ${active ? 'включён' : 'отключён'}`)
    } catch (err) {
      if (!mounted.current || isAbort(err)) return
      if (isSessionGone(err)) {
        expire()
        return
      }
      if (isGone(err)) {
        headingRef.current?.focus()
        removeRow(row.id)
        setAnnouncement(`${row.email} больше не найден и убран из списка.`)
        return
      }
      setActionError(
        `${row.email}: ${adminErrorMessage(err, 'Не удалось изменить состояние участника. Повторите попытку.')}`,
      )
    } finally {
      if (mounted.current) setRowPending(row.id, false)
    }
  }

  const openReset = (row: ParticipantAccount, event: MouseEvent<HTMLButtonElement>) => {
    setResetTarget({ account: row, trigger: event.currentTarget })
  }

  // The list is newest first, so a created participant goes to the top. An
  // unloaded or failed list is left alone: it shows the account on reload.
  const addRow = useCallback((account: ParticipantAccount) => {
    setLoad((current) =>
      current.status === 'ready'
        ? { ...current, items: [account, ...current.items.filter((row) => row.id !== account.id)] }
        : current,
    )
    setActionError(null)
    setAnnouncement(`${account.email} добавлен`)
  }, [])

  const restoreAddFocus = useCallback(() => {
    if (addRef.current?.isConnected) addRef.current.focus()
    else headingRef.current?.focus()
  }, [])

  const trigger = resetTarget?.trigger
  const restoreFocus = useCallback(() => {
    if (trigger?.isConnected) trigger.focus()
    else headingRef.current?.focus()
  }, [trigger])

  return (
    <div className="page admin-page">
      <div className="page-header">
        <h1 ref={headingRef} tabIndex={-1}>
          Участники
        </h1>
        <button ref={addRef} type="button" className="primary" onClick={() => setCreating(true)}>
          Добавить участника
        </button>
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
      {load.status === 'ready' && (
        <p role="status" aria-live="polite" className="admin-status">
          {announcement}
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
              {load.items.map((row, index) => {
                const busy = pending.has(row.id)
                const emailId = `${ids}-email-${index}`
                return (
                  <tr key={row.id}>
                    <th scope="row" id={emailId} className="admin-email">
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
                    <td>
                      <div className="admin-actions">
                        <button
                          type="button"
                          className={row.active ? 'danger' : undefined}
                          aria-disabled={busy ? 'true' : undefined}
                          aria-describedby={emailId}
                          onClick={() => void toggleActive(row)}
                        >
                          {busy ? (row.active ? 'Отключение…' : 'Включение…') : row.active ? 'Отключить' : 'Включить'}
                        </button>
                        <button
                          type="button"
                          disabled={busy}
                          aria-describedby={emailId}
                          onClick={(event) => openReset(row, event)}
                        >
                          Сбросить пароль
                        </button>
                      </div>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      )}
      {creating && (
        <ParticipantCreateDialog
          onClose={() => setCreating(false)}
          onCreated={addRow}
          restoreFocus={restoreAddFocus}
        />
      )}
      {resetTarget && (
        <ParticipantResetDialog
          account={resetTarget.account}
          onClose={() => setResetTarget(null)}
          onReset={(id) => updateRow(id, { must_change_password: true })}
          onGone={removeRow}
          restoreFocus={restoreFocus}
        />
      )}
    </div>
  )
}
