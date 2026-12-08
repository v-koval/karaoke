import { useEffect, useId, useRef, useState, type FormEvent, type KeyboardEvent } from 'react'
import { ApiError, isAbort } from '../api/client'
import { resetParticipantPassword, type ParticipantAccount } from '../api/participants'
import { useAuth } from '../auth/AuthProvider'
import {
  adminErrorMessage,
  isGone,
  isSessionGone,
  MAX_PASSWORD,
  MIN_PASSWORD,
  PASSWORD_LENGTH_MESSAGE,
  passwordLength,
} from './errors'
import './admin.css'

const FOCUSABLE =
  'a[href], button:not([disabled]), select:not([disabled]), input:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'

type Phase = 'form' | 'issued' | 'gone'

export interface ParticipantResetDialogProps {
  account: ParticipantAccount
  /** Called when the dialog closes; all password state is discarded with it. */
  onClose(): void
  /** Called after the server confirmed the reset. */
  onReset?(id: string): void
  /** Called when the server no longer knows the participant (404). */
  onGone?(id: string): void
  /**
   * Returns focus when the dialog unmounts. Without it, focus goes back to the
   * element focused at mount, which some browsers never focus on click.
   */
  restoreFocus?(): void
}

/**
 * One-time temporary password reset. The admin chooses a 12–128 character
 * password; after success the form is replaced by the password the server
 * returned, shown only until the dialog closes. Nothing is persisted.
 */
export function ParticipantResetDialog({ account, onClose, onReset, onGone, restoreFocus }: ParticipantResetDialogProps) {
  const ids = useId()
  const { expire } = useAuth()
  const [password, setPassword] = useState('')
  const [issued, setIssued] = useState<string | null>(null)
  const [phase, setPhase] = useState<Phase>('form')
  const [error, setError] = useState<string | null>(null)
  const [submitting, setSubmitting] = useState(false)
  const submittingRef = useRef(false)
  const ctrlRef = useRef<AbortController | null>(null)
  const dialogRef = useRef<HTMLDivElement>(null)
  const inputRef = useRef<HTMLInputElement>(null)
  const secretRef = useRef<HTMLElement>(null)
  const closeRef = useRef<HTMLButtonElement>(null)
  const restoreRef = useRef(restoreFocus)
  restoreRef.current = restoreFocus

  useEffect(() => {
    const opener = document.activeElement instanceof HTMLElement ? document.activeElement : null
    inputRef.current?.focus()
    return () => {
      ctrlRef.current?.abort()
      ctrlRef.current = null
      if (restoreRef.current) restoreRef.current()
      else if (opener?.isConnected) opener.focus()
    }
  }, [])

  // The form disappears after success or a 404: focus what replaced it.
  useEffect(() => {
    if (phase === 'issued') secretRef.current?.focus()
    else if (phase === 'gone') closeRef.current?.focus()
  }, [phase])

  // A control that disappears drops focus to <body>: bring it back to the dialog.
  useEffect(() => {
    const dialog = dialogRef.current
    const active = document.activeElement
    if (dialog && (active === null || active === document.body)) dialog.focus()
  })

  const close = () => {
    if (submittingRef.current) return
    // The dialog may stay mounted after onClose (a caller that keeps it), so
    // the secret is dropped here as well as on unmount.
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
    if (submittingRef.current || phase !== 'form') return
    setError(null)
    const length = passwordLength(password)
    if (length < MIN_PASSWORD || length > MAX_PASSWORD) {
      setError(PASSWORD_LENGTH_MESSAGE)
      return
    }
    const ctrl = new AbortController()
    ctrlRef.current = ctrl
    submittingRef.current = true
    setSubmitting(true)
    try {
      const result = await resetParticipantPassword(account.id, password, ctrl.signal)
      if (ctrl.signal.aborted) return
      setPassword('')
      setIssued(result.temporary_password)
      setPhase('issued')
      onReset?.(account.id)
    } catch (err) {
      if (ctrl.signal.aborted || isAbort(err)) return
      if (isSessionGone(err)) {
        expire()
        return
      }
      if (isGone(err)) {
        setPassword('')
        setPhase('gone')
        setError('Участник больше не найден и убран из списка.')
        onGone?.(account.id)
        return
      }
      setError(
        err instanceof ApiError && err.code === 'invalid_password'
          ? PASSWORD_LENGTH_MESSAGE
          : adminErrorMessage(err, 'Не удалось сбросить пароль. Повторите попытку.'),
      )
    } finally {
      submittingRef.current = false
      if (!ctrl.signal.aborted) {
        ctrlRef.current = null
        setSubmitting(false)
      }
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

        {phase === 'form' && (
          <form onSubmit={(e) => void submit(e)} noValidate>
            <label htmlFor={`${ids}-password`}>Временный пароль</label>
            <input
              ref={inputRef}
              id={`${ids}-password`}
              type="text"
              autoComplete="off"
              spellCheck={false}
              autoCapitalize="off"
              data-1p-ignore=""
              data-lpignore="true"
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
        )}

        {phase === 'issued' && issued !== null && (
          <>
            <p>Временный пароль:</p>
            <p className="admin-secret">
              <code ref={secretRef} tabIndex={-1}>
                {issued}
              </code>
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

        {phase === 'gone' && (
          <>
            <p role="alert" className="form-error">
              {error}
            </p>
            <div className="actions">
              <button ref={closeRef} type="button" className="primary" onClick={close}>
                Закрыть
              </button>
            </div>
          </>
        )}
      </div>
    </div>
  )
}
