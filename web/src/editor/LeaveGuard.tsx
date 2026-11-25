import { useEffect, useRef, useState } from 'react'
import { useBlocker } from 'react-router-dom'
import { useRevision, type SaveState } from './RevisionProvider'

const SAVABLE: ReadonlySet<SaveState> = new Set(['pending', 'saving', 'saved'])

const REASONS: Partial<Record<SaveState, string>> = {
  conflict: 'На сервере есть более новая версия — сохранить поверх неё нельзя.',
  offline: 'Нет связи с сервером.',
  invalid: 'Сервер или проверка отклонили изменения.',
  error: 'Сохранить не удалось (например, истекла сессия).',
}

/**
 * Blocks every in-app navigation (links, shell navigation, programmatic and
 * 401 redirects) while the editor holds edits that are not stored in a
 * revision, and asks what to do: stay, save and exit (waits for every edit,
 * including those made during an in-flight save), download a local copy and
 * exit, or explicitly leave without saving. Requires a data router.
 */
export function LeaveGuard() {
  const rev = useRevision()
  const blocker = useBlocker(({ currentLocation, nextLocation }) => rev.dirty && currentLocation.pathname !== nextLocation.pathname)
  const blockerRef = useRef(blocker)
  blockerRef.current = blocker
  const [busy, setBusy] = useState(false)
  const [failed, setFailed] = useState(false)
  const firstButton = useRef<HTMLButtonElement>(null)

  const blocked = blocker.state === 'blocked'
  useEffect(() => {
    if (blocked) firstButton.current?.focus()
    else {
      setBusy(false)
      setFailed(false)
    }
  }, [blocked])

  if (!blocked) return null

  const stay = () => blockerRef.current.reset?.()
  const leave = () => blockerRef.current.proceed?.()
  const saveAndExit = async () => {
    setBusy(true)
    setFailed(false)
    try {
      await rev.saveNow()
      setBusy(false)
      if (blockerRef.current.state === 'blocked') blockerRef.current.proceed?.()
    } catch {
      setBusy(false)
      setFailed(true)
    }
  }
  const downloadAndExit = () => {
    rev.downloadLocalCopy()
    leave()
  }

  const canSave = SAVABLE.has(rev.save.state)
  return (
    <div className="leave-backdrop">
      <div
        className="card leave-dialog"
        role="dialog"
        aria-modal="true"
        aria-labelledby="leave-title"
        aria-describedby="leave-text"
        onKeyDown={(e) => {
          if (e.key === 'Escape' && !busy) stay()
        }}
      >
        <h2 id="leave-title">Есть несохранённые изменения</h2>
        <p id="leave-text">
          {canSave
            ? 'Последние правки ещё не сохранены на сервере.'
            : `${REASONS[rev.save.state] ?? ''} Правки сейчас есть только в этой вкладке.`}
        </p>
        {failed && <p className="field-error">Не удалось сохранить — изменения не потеряны.</p>}
        <div className="actions">
          <button ref={firstButton} type="button" onClick={stay} disabled={busy}>
            Остаться
          </button>
          {canSave ? (
            <button type="button" onClick={() => void saveAndExit()} disabled={busy}>
              {busy ? 'Сохранение…' : 'Сохранить и выйти'}
            </button>
          ) : (
            <button type="button" onClick={downloadAndExit}>
              Скачать локальную копию и выйти
            </button>
          )}
          <button type="button" className="danger" onClick={leave} disabled={busy}>
            Выйти без сохранения
          </button>
        </div>
      </div>
    </div>
  )
}
