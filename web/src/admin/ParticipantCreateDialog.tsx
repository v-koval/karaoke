import { useEffect, useId, useRef, useState, type FormEvent } from 'react'
import { ApiError, isAbort } from '../api/client'
import { createParticipant, type ParticipantAccount } from '../api/participants'
import { useAuth } from '../auth/AuthProvider'
import { trapTab } from './dialogFocus'
import { adminErrorMessage, isSessionGone } from './errors'
import './admin.css'

const INVALID_EMAIL = 'Введите корректный адрес электронной почты.'

export interface ParticipantCreateDialogProps {
  /** Called when the dialog closes; the temporary password is discarded with it. */
  onClose(): void
  /** Called once the server created the participant. */
  onCreated(account: ParticipantAccount): void
  /** Returns focus when the dialog unmounts. */
  restoreFocus?(): void
}

/**
 * Adds a participant by email. The server generates the temporary password;
 * it is shown once, until the dialog closes, and must be changed at first login.
 */
export function ParticipantCreateDialog({ onClose, onCreated, restoreFocus }: ParticipantCreateDialogProps) {
  const ids = useId()
  const { expire } = useAuth()
  const [email, setEmail] = useState('')
  const [created, setCreated] = useState<{ email: string; password: string } | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [emailInvalid, setEmailInvalid] = useState(false)
  const [submitting, setSubmitting] = useState(false)
  const submittingRef = useRef(false)
  const ctrlRef = useRef<AbortController | null>(null)
  const dialogRef = useRef<HTMLDivElement>(null)
  const inputRef = useRef<HTMLInputElement>(null)
  const secretRef = useRef<HTMLElement>(null)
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

  useEffect(() => {
    if (created) secretRef.current?.focus()
  }, [created])

  // A control that disappears drops focus to <body>: bring it back to the dialog.
  useEffect(() => {
    const dialog = dialogRef.current
    const active = document.activeElement
    if (dialog && (active === null || active === document.body)) dialog.focus()
  })

  const close = () => {
    if (submittingRef.current) return
    setCreated(null)
    onClose()
  }

  const submit = async (event: FormEvent) => {
    event.preventDefault()
    if (submittingRef.current || created) return
    setError(null)
    setEmailInvalid(false)
    const value = email.trim()
    if (!value || !value.includes('@')) {
      setEmailInvalid(true)
      setError(INVALID_EMAIL)
      inputRef.current?.focus()
      return
    }
    const ctrl = new AbortController()
    ctrlRef.current = ctrl
    submittingRef.current = true
    setSubmitting(true)
    try {
      const result = await createParticipant(value, ctrl.signal)
      if (ctrl.signal.aborted) return
      setCreated({ email: result.participant.email, password: result.temporary_password })
      onCreated(result.participant)
    } catch (err) {
      if (ctrl.signal.aborted || isAbort(err)) return
      if (isSessionGone(err)) {
        expire()
        return
      }
      if (err instanceof ApiError && err.code === 'invalid_email') {
        setEmailInvalid(true)
        setError(INVALID_EMAIL)
      } else if (err instanceof ApiError && err.code === 'account_exists') {
        setEmailInvalid(true)
        setError('Аккаунт с этим адресом уже есть.')
      } else {
        setError(adminErrorMessage(err, 'Не удалось добавить участника. Повторите попытку.'))
      }
      inputRef.current?.focus()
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
        onKeyDown={(e) => {
          if (e.key === 'Escape') {
            e.stopPropagation()
            close()
          } else trapTab(e, dialogRef.current)
        }}
      >
        <h2 id={`${ids}-title`}>Новый участник</h2>

        {!created && (
          <form onSubmit={(e) => void submit(e)} noValidate>
            <label htmlFor={`${ids}-email`}>Электронная почта</label>
            <input
              ref={inputRef}
              id={`${ids}-email`}
              type="email"
              autoComplete="off"
              spellCheck={false}
              autoCapitalize="off"
              value={email}
              disabled={submitting}
              aria-invalid={emailInvalid ? true : undefined}
              aria-describedby={`${ids}-hint`}
              onChange={(e) => setEmail(e.target.value)}
            />
            <p id={`${ids}-hint`} className="muted">
              Временный пароль создаст сервер. Участник сменит его при первом входе.
            </p>
            {error && (
              <p role="alert" className="form-error">
                {error}
              </p>
            )}
            <div className="actions">
              <button type="submit" className="primary" disabled={submitting}>
                {submitting ? 'Добавление…' : 'Добавить'}
              </button>
              <button type="button" onClick={close} disabled={submitting}>
                Отмена
              </button>
            </div>
          </form>
        )}

        {created && (
          <>
            <p className="admin-account">{created.email}</p>
            <p>Временный пароль:</p>
            <p className="admin-secret">
              <code ref={secretRef} tabIndex={-1}>
                {created.password}
              </code>
            </p>
            <p role="status" className="admin-warning">
              Пароль показан только один раз. Передайте его участнику лично; при первом входе потребуется сменить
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
