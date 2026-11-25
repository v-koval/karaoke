import { useCallback, useEffect, useId, useRef, useState, type FormEvent } from 'react'
import { ApiError } from '../api/client'
import { updateProduction, type Language, type Production } from '../api/productions'
import { useOptionalAuth } from '../auth/AuthProvider'
import { useRevision } from './RevisionProvider'

interface Draft {
  title: string
  artist: string
  language: Language
}

const fromProduction = (p: Production): Draft => ({ title: p.title, artist: p.artist, language: p.language })
const same = (a: Draft, b: Draft) => a.title === b.title && a.artist === b.artist && a.language === b.language

function message(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.status === 0) return 'Нет связи с сервером — метаданные не сохранены'
    if (err.status === 401) return 'Сессия истекла — войдите снова'
    return err.message
  }
  return 'Не удалось сохранить метаданные'
}

/**
 * Production title, artist and language, saved explicitly with PATCH
 * /v1/productions/{id}. Unsaved or failed changes are registered with the
 * revision provider, so the leave guard blocks navigation and "save and exit"
 * stores them too — including edits typed while a save was in flight.
 */
export function MetadataForm({ production, onSaved }: { production: Production; onSaved(p: Production): void }) {
  const rev = useRevision()
  const expire = useOptionalAuth()?.expire
  const ids = useId()
  const [draft, setDraft] = useState<Draft>(() => fromProduction(production))
  const [state, setState] = useState<'idle' | 'saving' | 'saved' | 'error'>('idle')
  const [error, setError] = useState<string | null>(null)
  const draftRef = useRef(draft)
  draftRef.current = draft
  const serverRef = useRef(production)
  serverRef.current = production
  const inFlight = useRef<Promise<void> | null>(null)

  const dirty = !same(draft, fromProduction(production))

  /**
   * Sends the current draft once (or joins the request already in flight).
   * On success the server's values become the clean draft — unless the user
   * typed more meanwhile, in which case the newer draft is kept (still dirty).
   */
  const sendOnce = useCallback((): Promise<void> => {
    if (inFlight.current) return inFlight.current
    const sent = draftRef.current
    setState('saving')
    setError(null)
    const p = updateProduction(serverRef.current.id, { title: sent.title, artist: sent.artist, language: sent.language })
      .then(
        (updated) => {
          serverRef.current = updated
          onSaved(updated)
          if (same(draftRef.current, sent)) {
            // Adopt server normalization (e.g. trimmed text) as the clean draft.
            const clean = fromProduction(updated)
            draftRef.current = clean
            setDraft(clean)
            setState('saved')
          } else {
            setState('idle')
          }
        },
        (err: unknown) => {
          if (err instanceof ApiError && err.status === 401) expire?.()
          setState('error')
          setError(message(err))
          throw err
        },
      )
      .finally(() => {
        inFlight.current = null
      })
    inFlight.current = p
    return p
  }, [onSaved, expire])

  /**
   * Saves until the latest draft is stored: waits for a request in flight,
   * then sends whatever was typed meanwhile, one request at a time. Rejects
   * on the first failure, keeping the newer draft. Used by saveNow() and the
   * leave guard.
   */
  const drain = useCallback(async (): Promise<void> => {
    for (;;) {
      if (inFlight.current) await inFlight.current
      if (same(draftRef.current, fromProduction(serverRef.current))) return
      await sendOnce()
    }
  }, [sendOnce])

  const { registerExternal } = rev
  useEffect(() => {
    registerExternal('metadata', dirty ? { dirty: true, save: drain } : null)
  }, [dirty, drain, registerExternal])
  useEffect(() => () => registerExternal('metadata', null), [registerExternal])

  const change = (patch: Partial<Draft>) => {
    const next = { ...draftRef.current, ...patch }
    draftRef.current = next
    setDraft(next)
    if (state === 'saved') setState('idle')
  }

  const onSubmit = (ev: FormEvent) => {
    ev.preventDefault()
    sendOnce().catch(() => {})
  }

  return (
    <form className="metadata-form" onSubmit={onSubmit}>
      <div className="field">
        <label htmlFor={`${ids}-title`}>Название</label>
        <input id={`${ids}-title`} value={draft.title} maxLength={500} onChange={(e) => change({ title: e.target.value })} />
      </div>
      <div className="field">
        <label htmlFor={`${ids}-artist`}>Исполнитель</label>
        <input id={`${ids}-artist`} value={draft.artist} maxLength={500} onChange={(e) => change({ artist: e.target.value })} />
      </div>
      <div className="field">
        <label htmlFor={`${ids}-lang`}>Язык исполнения</label>
        <select id={`${ids}-lang`} value={draft.language} onChange={(e) => change({ language: e.target.value as Language })}>
          <option value="ru">Русский</option>
          <option value="en">English</option>
        </select>
      </div>
      <p className="muted">
        Язык фиксируется в заданиях распознавания при их создании: он влияет на распознавание нового загруженного источника и не
        переписывает уже распознанный текст. Язык строк текста меняется отдельно в редакторе текста.
      </p>
      <div className="actions">
        <button type="submit" disabled={!dirty || state === 'saving'}>
          {state === 'saving' ? 'Сохранение…' : 'Сохранить метаданные'}
        </button>
        <span aria-live="polite" className="muted">
          {state === 'saving' ? 'Сохранение метаданных…' : dirty ? 'Метаданные не сохранены' : state === 'saved' ? 'Метаданные сохранены' : ''}
        </span>
      </div>
      {error && (
        <p className="field-error" role="alert">
          {error}
        </p>
      )}
    </form>
  )
}
