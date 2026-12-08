import { useEffect, useId, useRef, useState, type FormEvent, type KeyboardEvent } from 'react'
import { ApiError, isAbort } from '../api/client'
import { resetParticipantPassword, type ParticipantAccount } from '../api/participants'
import { useAuth } from '../auth/AuthProvider'
import './admin.css'

const FOCUSABLE =
  'a[href], button:not([disabled]), select:not([disabled]), input:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'

export const MIN_PASSWORD = 12
export const MAX_PASSWORD = 128
const LENGTH_MESSAGE = `Пароль должен содержать от ${MIN_PASSWORD} до ${MAX_PASSWORD} символов.`

/** Counts Unicode code points, as the server's utf8.RuneCountInString does. */
function characterCount(value: string): number {
  return Array.from(value).length
}

/** A revoked or disabled session: the caller expires it instead of showing an error. */
export function isSessionGone(err: unknown): boolean {
  return err instanceof ApiError && (err.status === 401 || (err.status === 403 && err.code === 'account_disabled'))
}

/** Generic Russian messages; server problem text is never shown. */
export function adminErrorMessage(err: unknown, fallback: string): string {
  if (err instanceof ApiError) {
    if (err.status === 403) return 'Недостаточно прав.'
    if (err.status === 404) return 'Участник не найден. Обновите список.'
    if (err.status === 429) return 'Слишком много запросов. Повторите позже.'
  }
  return fallback
}

export interface ParticipantResetDialogProps {
  account: ParticipantAccount
  /** Called when the dialog closes; all password state is discarded with it. */
  onClose(): void
  /** Called after the server confirmed the reset. */
  onReset?(id: string): void
}

/**
 * One-time temporary password reset. The admin chooses a 12–128 character
 * password; after success the form is replaced by the password the server
 * returned, shown only until the dialog closes. Nothing is persisted.
 */
export function ParticipantResetDialog({ account, onClose, onReset }: ParticipantResetDialogProps) {
  const ids = useId()
  const { expire } = useAuth()
  const [password, setPassword] = useState('')
  const [issued, setIssued] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [submitting, setSubmitting] = useState(false)
  const submittingRef = useRef(false)
  const disposed = useRef(false)
  const dialogRef = useRef<HTMLDivElement>(null)
  const inputRef = useRef<HTMLInputElement>(null)

  useEffect(() => {
    disposed.current = false
    const opener = document.activeElement instanceof HTMLElement ? document.activeElement : null
    inputRef.current?.focus()
    return () => {
      disposed.current = true
      if (opener?.isConnected) opener.focus()
    }
  }, [])

  // A control that disappears (the form after success) drops focus to <body>.
  useEffect(() => {
    const dialog = dialogRef.current
    const active = document.activeElement
    if (dialog && (active === null || active === document.body)) dialog.focus()
  })

  const close = () => {
    if (submittingRef.current) return
    setPassword('')
    setIssued(null)
    onClose()
  }

  const trapTab = (e: KeyboardEvent<HTMLDivElement>) => {
    const dialog = dialogRef.current
    if (e.key !== 'Tab' || !dialog) return
    const items = [...dialog.querySelectorAll<HTMLElement>(FOCUSABLE)]
    const active = document.activeElement
    if (items.length === 0) {
      e.preventDefault()
      dialog.focus()
      return
    }
    const first = items[0]
    const last = items[items.length - 1]
    if (e.shiftKey && (active === first || active === dialog || !items.includes(active as HTMLElement))) {
      e.preventDefault()
      last.focus()
    } else if (!e.shiftKey && (active === last || !dialog.contains(active))) {
      e.preventDefault()
      first.focus()
    }
  }

  const submit = async (event: FormEvent) => {
    event.preventDefault()
    if (submittingRef.current) return
    setError(null)
    const length = characterCount(password)
    if (length < MIN_PASSWORD || length > MAX_PASSWORD) {
      setError(LENGTH_MESSAGE)
      return
    }
    submittingRef.current = true
    setSubmitting(true)
    try {
      const result = await resetParticipantPassword(account.id, password)
      if (disposed.current) return
      setPassword('')
      setIssued(result.temporary_password)
      onReset?.(account.id)
    } catch (err) {
      if (disposed.current || isAbort(err)) return
      if (isSessionGone(err)) {
        expire()
        return
      }
      setError(
        err instanceof ApiError && err.code === 'invalid_password'
          ? LENGTH_MESSAGE
          : adminErrorMessage(err, 'Не удалось сбросить пароль. Повторите попытку.'),
      )
    } finally {
      submittingRef.current = false
      if (!disposed.current) setSubmitting(false)
    }
  }

  return (
    <div className="admin-backdrop">
      <div
        ref={dialogRef}
        tabIndex={-1}
        className="card admin-dialog"
        role="dialog"
        aria-modal="true"
        aria-labelledby={`${ids}-title`}
        aria-describedby={`${ids}-account`}
        onKeyDown={(e) => {
          if (e.key === 'Escape') {
            e.stopPropagation()
            close()
          } else trapTab(e)
        }}
      >
        <h2 id={`${ids}-title`}>Сброс пароля участника</h2>
        <p id={`${ids}-account`} className="admin-account">
          {account.email}
        </p>

        {issued === null ? (
          <form onSubmit={(e) => void submit(e)} noValidate>
            <label htmlFor={`${ids}-password`}>Временный пароль</label>
            <input
              ref={inputRef}
              id={`${ids}-password`}
              type="text"
              autoComplete="off"
              spellCheck={false}
              autoCapitalize="off"
              value={password}
              disabled={submitting}
              aria-describedby={`${ids}-hint`}
              onChange={(e) => setPassword(e.target.value)}
            />
            <p id={`${ids}-hint`} className="muted">
              От {MIN_PASSWORD} до {MAX_PASSWORD} символов. Передайте пароль участнику лично.
            </p>
            {error && (
              <p role="alert" className="form-error">
                {error}
              </p>
            )}
            <div className="actions">
              <button type="submit" className="primary" disabled={submitting}>
                {submitting ? 'Сброс…' : 'Сбросить пароль'}
              </button>
              <button type="button" onClick={close} disabled={submitting}>
                Закрыть
              </button>
            </div>
          </form>
        ) : (
          <>
            <p>Временный пароль:</p>
            <p className="admin-secret">
              <code>{issued}</code>
            </p>
            <p role="status" className="admin-warning">
              Пароль показан только один раз. Все прежние сеансы участника завершены; при входе потребуется сменить
              пароль.
            </p>
            <div className="actions">
              <button type="button" className="primary" onClick={close}>
                Закрыть
              </button>
            </div>
          </>
        )}
      </div>
    </div>
  )
}
