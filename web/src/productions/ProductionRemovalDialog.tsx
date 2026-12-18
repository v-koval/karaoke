import { useEffect, useId, useRef, useState, type FormEvent } from 'react'
import { ApiError, isAbort } from '../api/client'
import { deleteProduction, unpublishProduction, type Production } from '../api/productions'
import { useOptionalAuth } from '../auth/AuthProvider'
import { trapTab } from '../admin/dialogFocus'
import { adminErrorMessage, isSessionGone } from '../admin/errors'
import '../admin/admin.css'

export type RemovalMode = 'unpublish' | 'delete'

export interface ProductionRemovalDialogProps {
  production: Pick<Production, 'id' | 'title'>
  mode: RemovalMode
  onClose(): void
  /** Unpublish succeeded: the production as the server now reports it. */
  onUnpublished?(production: Production): void
  /** Delete succeeded: the production and its files are gone. */
  onDeleted?(): void
}

/** Same comparison for the typed confirmation and the title: trimmed, case-insensitive. */
function sameTitle(a: string, b: string): boolean {
  return a.trim().toLocaleLowerCase('ru') === b.trim().toLocaleLowerCase('ru')
}

function errorMessage(err: unknown, mode: RemovalMode): string {
  if (err instanceof ApiError) {
    if (err.code === 'published') return 'Постановка в каталоге участников. Сначала снимите её с публикации.'
    if (err.code === 'not_published') return 'У постановки нет опубликованного пакета — снимать с публикации нечего.'
    if (err.status === 404) return 'Постановка не найдена: возможно, её уже удалили.'
  }
  return adminErrorMessage(
    err,
    mode === 'delete' ? 'Не удалось удалить постановку. Повторите попытку.' : 'Не удалось снять с публикации. Повторите попытку.',
  )
}

/**
 * Admin confirmation for taking a production out of the participant catalog
 * (reversible) or deleting it with all its data (irreversible; the admin
 * types the title to confirm).
 */
export function ProductionRemovalDialog({ production, mode, onClose, onUnpublished, onDeleted }: ProductionRemovalDialogProps) {
  const ids = useId()
  const auth = useOptionalAuth()
  const [typed, setTyped] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [submitting, setSubmitting] = useState(false)
  const submittingRef = useRef(false)
  const ctrlRef = useRef<AbortController | null>(null)
  const dialogRef = useRef<HTMLDivElement>(null)
  const firstRef = useRef<HTMLInputElement & HTMLButtonElement>(null)
  const isDelete = mode === 'delete'
  const confirmed = !isDelete || sameTitle(typed, production.title)

  useEffect(() => {
    const opener = document.activeElement instanceof HTMLElement ? document.activeElement : null
    firstRef.current?.focus()
    return () => {
      ctrlRef.current?.abort()
      ctrlRef.current = null
      if (opener?.isConnected) opener.focus()
    }
  }, [])

  const close = () => {
    if (submittingRef.current) return
    onClose()
  }

  const submit = async (event: FormEvent) => {
    event.preventDefault()
    if (submittingRef.current || !confirmed) return
    setError(null)
    const ctrl = new AbortController()
    ctrlRef.current = ctrl
    submittingRef.current = true
    setSubmitting(true)
    try {
      if (isDelete) {
        await deleteProduction(production.id, ctrl.signal)
        if (ctrl.signal.aborted) return
        onDeleted?.()
      } else {
        const updated = await unpublishProduction(production.id, ctrl.signal)
        if (ctrl.signal.aborted) return
        onUnpublished?.(updated)
      }
    } catch (err) {
      if (ctrl.signal.aborted || isAbort(err)) return
      if (isSessionGone(err)) {
        auth?.expire()
        return
      }
      setError(errorMessage(err, mode))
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
        aria-describedby={`${ids}-about`}
        onKeyDown={(e) => {
          if (e.key === 'Escape') {
            e.stopPropagation()
            close()
          } else trapTab(e, dialogRef.current)
        }}
      >
        <h2 id={`${ids}-title`}>{isDelete ? 'Удаление постановки' : 'Снятие с публикации'}</h2>
        <p className="admin-account">{production.title}</p>
        <form onSubmit={(e) => void submit(e)} noValidate>
          {isDelete ? (
            <>
              <p id={`${ids}-about`} className="admin-warning">
                Постановка будет удалена безвозвратно: исходник, все версии, пакеты, обложки и файлы в хранилище. У
                участников она исчезнет из избранного и истории.
              </p>
              <label htmlFor={`${ids}-confirm`}>Введите название постановки, чтобы подтвердить</label>
              <input
                ref={firstRef}
                id={`${ids}-confirm`}
                type="text"
                autoComplete="off"
                spellCheck={false}
                value={typed}
                disabled={submitting}
                onChange={(e) => setTyped(e.target.value)}
              />
            </>
          ) : (
            <p id={`${ids}-about`}>
              Участники перестанут видеть постановку в каталоге, избранном и истории. Версии и пакеты сохранятся — её
              можно вернуть в каталог в любой момент.
            </p>
          )}
          {error && (
            <p role="alert" className="form-error">
              {error}
            </p>
          )}
          <div className="actions">
            <button
              ref={isDelete ? undefined : firstRef}
              type="submit"
              className={isDelete ? 'danger' : 'primary'}
              disabled={submitting || !confirmed}
            >
              {isDelete ? (submitting ? 'Удаление…' : 'Удалить навсегда') : submitting ? 'Снятие…' : 'Снять с публикации'}
            </button>
            <button type="button" onClick={close} disabled={submitting}>
              Отмена
            </button>
          </div>
        </form>
      </div>
    </div>
  )
}
