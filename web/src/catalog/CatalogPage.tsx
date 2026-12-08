import { useCallback, useEffect, useRef, useState, type FormEvent } from 'react'
import { useSearchParams } from 'react-router-dom'
import { accompanimentLabels } from '../accompaniment'
import { ApiError, isAbort } from '../api/client'
import { listCatalog, type CatalogItem, type CatalogSort } from '../api/catalog'
import {
  addFavorite,
  clearHistory,
  deleteHistoryEntry,
  listFavorites,
  listHistory,
  removeFavorite,
  type HistoryItem,
} from '../api/library'
import { useAuth } from '../auth/AuthProvider'
import { LibrarySections } from '../library/LibrarySections'
import { CatalogRow } from './CatalogRow'
import './catalog.css'

type CatalogStatus = 'loading' | 'ready' | 'error'
type LanguageFilter = '' | CatalogItem['language']
type ModeFilter = '' | CatalogItem['accompaniment_mode']
const libraryPageLimit = 24

function languageFilter(value: string | null): LanguageFilter {
  return value === 'ru' || value === 'en' ? value : ''
}

function modeFilter(value: string | null): ModeFilter {
  return value === 'synth' || value === 'demucs_no_vocals' ? value : ''
}

function sortFilter(value: string | null): CatalogSort {
  return value === 'title' || value === 'artist' ? value : 'newest'
}

function appendRows<T extends CatalogItem>(current: T[], incoming: T[]): T[] {
  const result = [...current]
  for (const row of incoming) {
    const index = result.findIndex((existing) => existing.production_id === row.production_id)
    if (index >= 0) result[index] = row
    else result.push(row)
  }
  return result
}

export function CatalogPage() {
  const { expire } = useAuth()
  const [searchParams, setSearchParams] = useSearchParams()
  const q = searchParams.get('q') ?? ''
  const language = languageFilter(searchParams.get('language'))
  const accompanimentMode = modeFilter(searchParams.get('accompaniment_mode'))
  const sort = sortFilter(searchParams.get('sort'))
  const [searchInput, setSearchInput] = useState(q)

  const [items, setItems] = useState<CatalogItem[]>([])
  const [nextCursor, setNextCursor] = useState<string | null>(null)
  const [catalogStatus, setCatalogStatus] = useState<CatalogStatus>('loading')
  const [attempt, setAttempt] = useState(0)
  const [appendPending, setAppendPending] = useState(false)
  const [appendError, setAppendError] = useState(false)
  const catalogRequest = useRef(0)
  const catalogController = useRef<AbortController | null>(null)

  const [favorites, setFavorites] = useState<CatalogItem[]>([])
  const [history, setHistory] = useState<HistoryItem[]>([])
  const [favoritesLoading, setFavoritesLoadingState] = useState(true)
  const [historyLoading, setHistoryLoadingState] = useState(true)
  const favoritesLoadingRef = useRef(true)
  const historyLoadingRef = useRef(true)
  const [favoritesError, setFavoritesError] = useState(false)
  const [historyError, setHistoryError] = useState(false)
  const [favoritesNextCursor, setFavoritesNextCursor] = useState<string | null>(null)
  const [historyNextCursor, setHistoryNextCursor] = useState<string | null>(null)
  const [favoritesAppendPending, setFavoritesAppendPending] = useState(false)
  const [historyAppendPending, setHistoryAppendPending] = useState(false)
  const [favoritesAppendError, setFavoritesAppendError] = useState(false)
  const [historyAppendError, setHistoryAppendError] = useState(false)
  const [historyActionError, setHistoryActionError] = useState<'delete' | 'clear' | null>(null)
  const [favoriteMutationError, setFavoriteMutationError] = useState(false)
  const [pendingFavorites, setPendingFavorites] = useState<Set<string>>(new Set())
  const pendingFavoriteRef = useRef<Set<string>>(new Set())
  const favoriteGenerations = useRef(new Map<string, number>())
  // Confirmed favorite state per production, applied to responses that may predate the mutation.
  const favoriteOverrides = useRef(new Map<string, boolean>())
  const favoritesRequest = useRef(0)
  const historyRequest = useRef(0)
  const favoritesController = useRef<AbortController | null>(null)
  const historyController = useRef<AbortController | null>(null)

  useEffect(() => setSearchInput(q), [q])

  const setFavoritesLoading = useCallback((value: boolean) => {
    favoritesLoadingRef.current = value
    setFavoritesLoadingState(value)
  }, [])

  const setHistoryLoading = useCallback((value: boolean) => {
    historyLoadingRef.current = value
    setHistoryLoadingState(value)
  }, [])

  const handleAuthFailure = useCallback(
    (err: unknown): boolean => {
      if (
        err instanceof ApiError &&
        (err.status === 401 || (err.status === 403 && err.code === 'account_disabled'))
      ) {
        expire()
        return true
      }
      return false
    },
    [expire],
  )

  const applyFavoriteOverrides = useCallback(function <T extends CatalogItem>(rows: T[]): T[] {
    return rows.map((row) => {
      const override = favoriteOverrides.current.get(row.production_id)
      return override === undefined ? row : { ...row, is_favorite: override }
    })
  }, [])

  const confirmedFavorites = useCallback(
    (rows: CatalogItem[]): CatalogItem[] =>
      applyFavoriteOverrides(rows).filter((row) => favoriteOverrides.current.get(row.production_id) !== false),
    [applyFavoriteOverrides],
  )

  // The server orders favorites newest-first, so a favorite confirmed after the snapshot was
  // read belongs before it.
  const mergeFavoriteSnapshot = useCallback(
    (current: CatalogItem[], incoming: CatalogItem[]): CatalogItem[] => {
      const snapshot = confirmedFavorites(incoming)
      const committed = confirmedFavorites(current).filter(
        (row) =>
          favoriteOverrides.current.get(row.production_id) === true &&
          !snapshot.some((existing) => existing.production_id === row.production_id),
      )
      return [...committed, ...snapshot]
    },
    [confirmedFavorites],
  )

  const mergeFavoritePage = useCallback(
    (current: CatalogItem[], incoming: CatalogItem[]): CatalogItem[] =>
      appendRows(confirmedFavorites(current), confirmedFavorites(incoming)),
    [confirmedFavorites],
  )

  useEffect(() => {
    const id = ++catalogRequest.current
    catalogController.current?.abort()
    const ctrl = new AbortController()
    catalogController.current = ctrl
    setItems([])
    setNextCursor(null)
    setCatalogStatus('loading')
    setAppendPending(false)
    setAppendError(false)

    listCatalog({ q, language, accompaniment_mode: accompanimentMode, sort, limit: 24 }, ctrl.signal).then(
      (response) => {
        if (id !== catalogRequest.current || ctrl.signal.aborted) return
        setItems(applyFavoriteOverrides(response.items))
        setNextCursor(response.next_cursor)
        setCatalogStatus('ready')
      },
      (err: unknown) => {
        if (id !== catalogRequest.current || ctrl.signal.aborted || isAbort(err)) return
        handleAuthFailure(err)
        setCatalogStatus('error')
      },
    )
    return () => {
      ctrl.abort()
      if (catalogController.current === ctrl) catalogController.current = null
    }
  }, [q, language, accompanimentMode, sort, attempt, handleAuthFailure, applyFavoriteOverrides])

  useEffect(
    () => () => {
      catalogRequest.current += 1
      catalogController.current?.abort()
    },
    [],
  )

  const loadMore = useCallback(async () => {
    if (!nextCursor || appendPending || catalogStatus !== 'ready') return
    const id = ++catalogRequest.current
    catalogController.current?.abort()
    const ctrl = new AbortController()
    catalogController.current = ctrl
    setAppendPending(true)
    setAppendError(false)
    try {
      const response = await listCatalog(
        { q, language, accompaniment_mode: accompanimentMode, sort, limit: 24, cursor: nextCursor },
        ctrl.signal,
      )
      if (id !== catalogRequest.current || ctrl.signal.aborted) return
      setItems((current) => applyFavoriteOverrides(appendRows(current, response.items)))
      setNextCursor(response.next_cursor)
    } catch (err) {
      if (id !== catalogRequest.current || ctrl.signal.aborted || isAbort(err)) return
      if (err instanceof ApiError && err.status === 400 && err.code === 'invalid_cursor') {
        // The server-side traversal expired or was replaced; retrying this
        // cursor can never succeed, so restart from the first page.
        setAttempt((value) => value + 1)
        return
      }
      handleAuthFailure(err)
      setAppendError(true)
    } finally {
      if (id === catalogRequest.current && !ctrl.signal.aborted) setAppendPending(false)
    }
  }, [nextCursor, appendPending, catalogStatus, q, language, accompanimentMode, sort, handleAuthFailure, applyFavoriteOverrides])

  const fetchFavorites = useCallback(
    async (append: boolean, cursor?: string) => {
      // An append must continue a settled snapshot, never race the snapshot that would replace it.
      if (append && favoritesLoadingRef.current) return
      const id = ++favoritesRequest.current
      favoritesController.current?.abort()
      const ctrl = new AbortController()
      favoritesController.current = ctrl
      if (append) {
        setFavoritesAppendPending(true)
        setFavoritesAppendError(false)
      } else {
        setFavoritesLoading(true)
        setFavoritesError(false)
        setFavoritesAppendPending(false)
        setFavoritesAppendError(false)
      }
      try {
        const response = await listFavorites(
          append ? { cursor, limit: libraryPageLimit } : { limit: libraryPageLimit },
          ctrl.signal,
        )
        if (id !== favoritesRequest.current || ctrl.signal.aborted) return
        setFavorites((current) =>
          append ? mergeFavoritePage(current, response.items) : mergeFavoriteSnapshot(current, response.items),
        )
        setFavoritesNextCursor(response.next_cursor)
      } catch (err) {
        if (id !== favoritesRequest.current || ctrl.signal.aborted || isAbort(err)) return
        handleAuthFailure(err)
        if (append) setFavoritesAppendError(true)
        else setFavoritesError(true)
      } finally {
        if (id === favoritesRequest.current) {
          if (append) setFavoritesAppendPending(false)
          else setFavoritesLoading(false)
        }
      }
    },
    [handleAuthFailure, mergeFavoritePage, mergeFavoriteSnapshot, setFavoritesLoading],
  )

  const fetchHistory = useCallback(
    async (append: boolean, cursor?: string) => {
      if (append && historyLoadingRef.current) return
      const id = ++historyRequest.current
      historyController.current?.abort()
      const ctrl = new AbortController()
      historyController.current = ctrl
      if (append) {
        setHistoryAppendPending(true)
        setHistoryAppendError(false)
      } else {
        setHistoryLoading(true)
        setHistoryError(false)
        setHistoryAppendPending(false)
        setHistoryAppendError(false)
      }
      try {
        const response = await listHistory(
          append ? { cursor, limit: libraryPageLimit } : { limit: libraryPageLimit },
          ctrl.signal,
        )
        if (id !== historyRequest.current || ctrl.signal.aborted) return
        setHistory((current) =>
          applyFavoriteOverrides(append ? appendRows(current, response.items) : response.items),
        )
        setHistoryNextCursor(response.next_cursor)
      } catch (err) {
        if (id !== historyRequest.current || ctrl.signal.aborted || isAbort(err)) return
        handleAuthFailure(err)
        if (append) setHistoryAppendError(true)
        else setHistoryError(true)
      } finally {
        if (id === historyRequest.current) {
          if (append) setHistoryAppendPending(false)
          else setHistoryLoading(false)
        }
      }
    },
    [handleAuthFailure, applyFavoriteOverrides, setHistoryLoading],
  )

  useEffect(() => {
    void fetchFavorites(false)
    void fetchHistory(false)
    return () => {
      favoritesRequest.current += 1
      historyRequest.current += 1
      favoritesController.current?.abort()
      historyController.current?.abort()
    }
  }, [fetchFavorites, fetchHistory])

  const toggleFavorite = useCallback(
    async (item: CatalogItem) => {
      const id = item.production_id
      if (pendingFavoriteRef.current.has(id)) return
      pendingFavoriteRef.current.add(id)
      const generation = (favoriteGenerations.current.get(id) ?? 0) + 1
      favoriteGenerations.current.set(id, generation)
      setPendingFavorites(new Set(pendingFavoriteRef.current))
      setFavoriteMutationError(false)
      const desired = !item.is_favorite
      try {
        await (desired ? addFavorite(id) : removeFavorite(id))
        if (favoriteGenerations.current.get(id) !== generation) return
        favoriteOverrides.current.set(id, desired)
        setItems(applyFavoriteOverrides)
        setHistory(applyFavoriteOverrides)
        // Update the loaded favorites in place instead of reloading page one: keyset cursors stay
        // valid when rows are removed, and a new favorite is the newest one, so it goes first.
        setFavorites((current) => {
          const updated = confirmedFavorites(current)
          if (!desired || updated.some((row) => row.production_id === id)) return updated
          return [{ ...item, is_favorite: true }, ...updated]
        })
      } catch (err) {
        if (favoriteGenerations.current.get(id) !== generation || isAbort(err)) return
        handleAuthFailure(err)
        setFavoriteMutationError(true)
      } finally {
        if (favoriteGenerations.current.get(id) === generation) {
          pendingFavoriteRef.current.delete(id)
          setPendingFavorites(new Set(pendingFavoriteRef.current))
        }
      }
    },
    [handleAuthFailure, applyFavoriteOverrides, confirmedFavorites],
  )

  const invalidateHistoryRequests = useCallback(() => {
    historyRequest.current += 1
    historyController.current?.abort()
    setHistoryAppendPending(false)
    setHistoryLoading(false)
  }, [setHistoryLoading])

  const removeHistory = useCallback(
    async (productionID: string) => {
      invalidateHistoryRequests()
      setHistoryActionError(null)
      try {
        await deleteHistoryEntry(productionID)
        setHistory((current) => current.filter((item) => item.production_id !== productionID))
      } catch (err) {
        if (isAbort(err)) return
        handleAuthFailure(err)
        setHistoryActionError('delete')
      }
    },
    [handleAuthFailure, invalidateHistoryRequests],
  )

  const removeAllHistory = useCallback(async () => {
    invalidateHistoryRequests()
    setHistoryActionError(null)
    try {
      await clearHistory()
      setHistory([])
      setHistoryNextCursor(null)
    } catch (err) {
      if (isAbort(err)) return
      handleAuthFailure(err)
      setHistoryActionError('clear')
    }
  }, [handleAuthFailure, invalidateHistoryRequests])

  const updateFilter = (name: 'language' | 'accompaniment_mode' | 'sort', value: string) => {
    setSearchParams((current) => {
      const next = new URLSearchParams(current)
      if (!value || (name === 'sort' && value === 'newest')) next.delete(name)
      else next.set(name, value)
      return next
    })
  }

  const search = (event: FormEvent) => {
    event.preventDefault()
    setSearchParams((current) => {
      const next = new URLSearchParams(current)
      if (searchInput) next.set('q', searchInput)
      else next.delete('q')
      return next
    })
  }

  return (
    <div className="page catalog-page">
      <h1>Каталог</h1>
      <form className="catalog-filters" role="search" onSubmit={search}>
        <div className="catalog-search">
          <label htmlFor="catalog-q">Поиск</label>
          <input
            id="catalog-q"
            type="search"
            value={searchInput}
            onChange={(event) => setSearchInput(event.target.value)}
          />
        </div>
        <div>
          <label htmlFor="catalog-language">Язык</label>
          <select id="catalog-language" value={language} onChange={(event) => updateFilter('language', event.target.value)}>
            <option value="">Все языки</option>
            <option value="ru">Русский</option>
            <option value="en">English</option>
          </select>
        </div>
        <div>
          <label htmlFor="catalog-mode">Фонограмма</label>
          <select
            id="catalog-mode"
            value={accompanimentMode}
            onChange={(event) => updateFilter('accompaniment_mode', event.target.value)}
          >
            <option value="">Любая</option>
            <option value="synth">{accompanimentLabels.synth}</option>
            <option value="demucs_no_vocals">{accompanimentLabels.demucs_no_vocals}</option>
          </select>
        </div>
        <div>
          <label htmlFor="catalog-sort">Сортировка</label>
          <select id="catalog-sort" value={sort} onChange={(event) => updateFilter('sort', event.target.value)}>
            <option value="newest">Сначала новые</option>
            <option value="title">По названию</option>
            <option value="artist">По исполнителю</option>
          </select>
        </div>
        <button type="submit" className="primary catalog-search-button">
          Найти
        </button>
      </form>

      {favoriteMutationError && <p role="alert">Не удалось изменить избранное.</p>}
      <LibrarySections
        favorites={favorites}
        history={history}
        favoritesLoading={favoritesLoading}
        historyLoading={historyLoading}
        favoritesError={favoritesError}
        historyError={historyError}
        favoritesNextCursor={favoritesNextCursor}
        historyNextCursor={historyNextCursor}
        favoritesAppendPending={favoritesAppendPending}
        historyAppendPending={historyAppendPending}
        favoritesAppendError={favoritesAppendError}
        historyAppendError={historyAppendError}
        historyActionError={historyActionError}
        pendingFavorites={pendingFavorites}
        onToggleFavorite={(item) => void toggleFavorite(item)}
        onDeleteHistory={(productionID) => void removeHistory(productionID)}
        onClearHistory={() => void removeAllHistory()}
        onLoadMoreFavorites={() => {
          if (favoritesNextCursor && !favoritesAppendPending && !favoritesLoading) {
            void fetchFavorites(true, favoritesNextCursor)
          }
        }}
        onLoadMoreHistory={() => {
          if (historyNextCursor && !historyAppendPending && !historyLoading) void fetchHistory(true, historyNextCursor)
        }}
      />

      <section className="catalog-results" aria-label="Каталог">
        <h2>Все песни</h2>
        {catalogStatus === 'loading' && <p role="status">Загрузка каталога…</p>}
        {catalogStatus === 'error' && (
          <div role="alert" className="card">
            <p>Не удалось загрузить каталог.</p>
            <button type="button" onClick={() => setAttempt((current) => current + 1)}>
              Повторить
            </button>
          </div>
        )}
        {catalogStatus === 'ready' && items.length === 0 && <p className="muted">Каталог пуст.</p>}
        {items.length > 0 && (
          <div className="catalog-list" role="list">
            {items.map((item) => (
              <CatalogRow
                key={item.production_id}
                item={item}
                favoritePending={pendingFavorites.has(item.production_id)}
                onToggleFavorite={(row) => void toggleFavorite(row)}
              />
            ))}
          </div>
        )}
        {appendError && <p role="alert">Не удалось загрузить следующую страницу.</p>}
        {nextCursor && catalogStatus === 'ready' && (
          <button type="button" className="load-more" disabled={appendPending} onClick={() => void loadMore()}>
            {appendPending ? 'Загрузка…' : 'Показать ещё'}
          </button>
        )}
      </section>
    </div>
  )
}
