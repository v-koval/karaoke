import { useEffect, useRef, useState } from 'react'
import { ApiError, isAbort } from '../api/client'
import { inCatalog, republishProduction, type Production } from '../api/productions'
import { useOptionalAuth } from '../auth/AuthProvider'
import { adminErrorMessage, isSessionGone } from '../admin/errors'
import { ProductionRemovalDialog, type RemovalMode } from './ProductionRemovalDialog'
import { formatDateTime } from './labels'

export interface PublicationPanelProps {
  production: Production
  /** The server reported a new catalog state (unpublish or republish). */
  onChange(production: Production): void
  /** The production was deleted. */
  onDeleted(): void
}

/**
 * Admin-only catalog controls of one production: take it out of the
 * participant catalog, put it back, or delete it once it is out.
 */
export function PublicationPanel({ production, onChange, onDeleted }: PublicationPanelProps) {
  const auth = useOptionalAuth()
  const [dialog, setDialog] = useState<RemovalMode | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [announce, setAnnounce] = useState('')
  const ctrlRef = useRef<AbortController | null>(null)

  useEffect(() => () => ctrlRef.current?.abort(), [])

  const listed = inCatalog(production)

  const republish = async () => {
    if (busy) return
    setError(null)
    const ctrl = new AbortController()
    ctrlRef.current = ctrl
    setBusy(true)
    try {
      const updated = await republishProduction(production.id, ctrl.signal)
      if (ctrl.signal.aborted) return
      onChange(updated)
      setAnnounce('Постановка возвращена в каталог участников.')
    } catch (err) {
      if (ctrl.signal.aborted || isAbort(err)) return
      if (isSessionGone(err)) {
        auth?.expire()
        return
      }
      setError(
        err instanceof ApiError && err.status === 404
          ? 'Постановка не найдена: возможно, её уже удалили.'
          : adminErrorMessage(err, 'Не удалось вернуть постановку в каталог. Повторите попытку.'),
      )
    } finally {
      if (!ctrl.signal.aborted) {
        ctrlRef.current = null
        setBusy(false)
      }
    }
  }

  return (
    <section className="card publication-panel" aria-labelledby="publication-title">
      <h2 id="publication-title">Публикация</h2>
      {listed && <p>Постановка опубликована: участники видят её в каталоге.</p>}
      {production.unpublished_at && (
        <p>
          Снята с публикации {formatDateTime(production.unpublished_at)}. Участники её не видят; новые версии тоже не
          появятся в каталоге, пока постановку не вернут.
        </p>
      )}
      {!production.has_packages && <p className="muted">Постановка ещё не опубликована.</p>}
      {error && (
        <p role="alert" className="form-error">
          {error}
        </p>
      )}
      <div className="actions">
        {listed && (
          <button type="button" onClick={() => setDialog('unpublish')}>
            Снять с публикации
          </button>
        )}
        {production.unpublished_at && (
          <button type="button" className="primary" disabled={busy} onClick={() => void republish()}>
            {busy ? 'Возврат…' : 'Вернуть в каталог'}
          </button>
        )}
        {!listed && (
          <button type="button" className="danger" disabled={busy} onClick={() => setDialog('delete')}>
            Удалить постановку
          </button>
        )}
      </div>
      {listed && <p className="muted">Удалить можно только постановку, снятую с публикации.</p>}
      <p role="status" className="visually-hidden">
        {announce}
      </p>
      {dialog && (
        <ProductionRemovalDialog
          production={production}
          mode={dialog}
          onClose={() => setDialog(null)}
          onUnpublished={(updated) => {
            setDialog(null)
            onChange(updated)
            setAnnounce('Постановка снята с публикации.')
          }}
          onDeleted={onDeleted}
        />
      )}
    </section>
  )
}
