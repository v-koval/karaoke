import { useEffect, useId, useRef, useState } from 'react'
import { ApiError, isAbort } from '../api/client'
import { imageSearchEnabled, pickBackground, searchBackgrounds, sourceLabel, type BackgroundCandidate, type BackgroundResults } from '../api/imageSearch'

// «Найти фон»: only on the button, the API searches album covers (Cover Art
// Archive, Deezer) and CC pictures by title (Openverse) and returns inlined
// thumbnails; picking stores the full image as a cover of the production.

export interface BackgroundSearchProps {
  productionId: string
  /** Awaited: «Сохранение…» stays until it settles (e.g. the cover list is refreshed). */
  onPicked(coverId: string): void | Promise<void>
}

function errorText(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.status === 429) return 'Слишком часто. Подождите несколько секунд.'
    if (err.code === 'invalid_token') return 'Результаты устарели. Найдите снова.'
    if (err.code === 'image_download_failed') return 'Не удалось скачать изображение. Выберите другое.'
    if (err.code === 'invalid_image' || err.code === 'image_too_large') return 'Изображение не подходит. Выберите другое.'
    if (err.code === 'network_error' || err.status === 0) return 'Нет связи с сервером.'
    if (err.code === 'image_search_unavailable' || err.status >= 500) return 'Сервисы поиска недоступны. Попробуйте позже.'
    if (err.status === 401 || err.status === 403) return 'Нет доступа — войдите снова.'
    if (err.code === 'not_found' || err.status === 404) return 'Запись не найдена или нет доступа.'
  }
  return 'Не получилось. Попробуйте позже.'
}

export function BackgroundSearch({ productionId, onPicked }: BackgroundSearchProps) {
  const ids = useId()
  const [enabled, setEnabled] = useState(false)
  const [searching, setSearching] = useState(false)
  const [picking, setPicking] = useState<string | null>(null)
  const [results, setResults] = useState<BackgroundResults | null>(null)
  const [error, setError] = useState('')
  const ctrl = useRef<AbortController | null>(null)
  const picked = useRef(onPicked)
  picked.current = onPicked
  const findButton = useRef<HTMLButtonElement>(null)
  // Set when results go away (stale token, successful pick): focus returns to
  // «Найти фон» once it is enabled again.
  const focusFind = useRef(false)

  useEffect(() => {
    const c = new AbortController()
    setEnabled(false)
    setResults(null)
    setError('')
    // A failed status request hides the panel like a disabled search.
    imageSearchEnabled(c.signal).then(setEnabled, () => {})
    return () => {
      c.abort()
      ctrl.current?.abort()
    }
  }, [productionId])

  const start = () => {
    ctrl.current?.abort()
    const c = new AbortController()
    ctrl.current = c
    setError('')
    return c
  }

  const busy = searching || picking !== null
  useEffect(() => {
    if (!focusFind.current || busy || !enabled) return
    focusFind.current = false
    findButton.current?.focus()
  })

  const live = (c: AbortController) => ctrl.current === c && !c.signal.aborted

  const fail = (err: unknown) => {
    if (err instanceof ApiError && err.code === 'image_search_disabled') {
      setEnabled(false)
      return
    }
    if (err instanceof ApiError && err.code === 'invalid_token') {
      setResults(null)
      focusFind.current = true
    }
    setError(errorText(err))
  }

  const search = async () => {
    const c = start()
    setSearching(true)
    setPicking(null)
    setResults(null)
    try {
      const found = await searchBackgrounds(productionId, c.signal)
      if (live(c)) setResults(found)
    } catch (err) {
      if (!isAbort(err) && live(c)) fail(err)
    } finally {
      if (live(c)) setSearching(false)
    }
  }

  const pick = async (token: string) => {
    const c = start()
    setPicking(token)
    try {
      const res = await pickBackground(productionId, token, c.signal)
      if (!live(c)) return
      await picked.current(res.cover.id)
      if (live(c)) focusFind.current = true
    } catch (err) {
      if (!isAbort(err) && live(c)) fail(err)
    } finally {
      if (live(c)) setPicking(null)
    }
  }

  if (!enabled) return null

  const group = (key: 'album' | 'by_title', heading: string) => {
    // Privacy guard: only server-inlined thumbnails, never a remote URL.
    const items = (results?.[key] ?? []).filter((c) => typeof c.thumbnail === 'string' && c.thumbnail.startsWith('data:image/'))
    const headingId = `${ids}-${key}`
    return (
      <div role="group" aria-labelledby={headingId} className="background-group">
        <h4 id={headingId}>{heading}</h4>
        {items.length === 0 ? (
          <p className="muted">Ничего не найдено</p>
        ) : (
          <ul className="background-candidates">
            {items.map((c) => (
              <li key={c.token}>
                <CandidateButton candidate={c} disabled={busy} onPick={() => void pick(c.token)} />
              </li>
            ))}
          </ul>
        )}
      </div>
    )
  }

  return (
    <div className="background-search">
      <div className="background-search-bar">
        <button type="button" ref={findButton} onClick={() => void search()} disabled={busy}>
          {searching ? 'Поиск…' : 'Найти фон'}
        </button>
        <p className="hint">Название и исполнитель будут отправлены в MusicBrainz, Deezer и Openverse.</p>
      </div>
      <p role="status" aria-live="polite" className="background-status">
        {picking !== null ? 'Сохранение…' : ''}
      </p>
      {error && (
        <p className="field-error" role="alert">
          {error}
        </p>
      )}
      {results && (
        <div className="background-results" aria-busy={busy}>
          {group('album', 'Обложка альбома')}
          {group('by_title', 'По названию')}
        </div>
      )}
    </div>
  )
}

function CandidateButton({ candidate: c, disabled, onPick }: { candidate: BackgroundCandidate; disabled: boolean; onPick(): void }) {
  return (
    <button type="button" className="background-candidate" disabled={disabled} onClick={onPick}>
      <img src={c.thumbnail} alt={`${c.title} — ${sourceLabel(c.source)}`} />
      {c.source === 'openverse' && c.credit && <span className="background-credit">{c.credit}</span>}
    </button>
  )
}
