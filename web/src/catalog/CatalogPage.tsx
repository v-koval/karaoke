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

function languageFilter(value: string | null): LanguageFilter {
  return value === 'ru' || value === 'en' ? value : ''
}

function modeFilter(value: string | null): ModeFilter {
  return value === 'synth' || value === 'demucs_no_vocals' ? value : ''
}

function sortFilter(value: string | null): CatalogSort {
  return value === 'title' || value === 'artist' ? value : 'newest'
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
  const [favoritesLoading, setFavoritesLoading] = useState(true)
  const [historyLoading, setHistoryLoading] = useState(true)
  const [favoritesError, setFavoritesError] = useState(false)
  const [historyError, setHistoryError] = useState(false)
  const [favoriteMutationError, setFavoriteMutationError] = useState(false)
  const [pendingFavorites, setPendingFavorites] = useState<Set<string>>(new Set())
  const pendingFavoriteRef = useRef<Set<string>>(new Set())
  const favoriteGenerations = useRef(new Map<string, number>())
  const favoritesRequest = useRef(0)
  const historyRequest = useRef(0)

  useEffect(() => setSearchInput(q), [q])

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
        setItems(response.items)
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
  }, [q, language, accompanimentMode, sort, attempt, handleAuthFailure])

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
      setItems((current) => [...current, ...response.items])
      setNextCursor(response.next_cursor)
    } catch (err) {
      if (id !== catalogRequest.current || ctrl.signal.aborted || isAbort(err)) return
      handleAuthFailure(err)
      setAppendError(true)
    } finally {
      if (id === catalogRequest.current && !ctrl.signal.aborted) setAppendPending(false)
    }
  }, [nextCursor, appendPending, catalogStatus, q, language, accompanimentMode, sort, handleAuthFailure])

  useEffect(() => {
    const ctrl = new AbortController()
    const favoriteID = ++favoritesRequest.current
    const historyID = ++historyRequest.current
    setFavoritesLoading(true)
    setHistoryLoading(true)
    setFavoritesError(false)
    setHistoryError(false)

    void Promise.allSettled([listFavorites(ctrl.signal), listHistory(ctrl.signal)]).then(([favoriteResult, historyResult]) => {
      if (favoriteID === favoritesRequest.current && !ctrl.signal.aborted) {
        if (favoriteResult.status === 'fulfilled') setFavorites(favoriteResult.value.items)
        else if (!isAbort(favoriteResult.reason)) {
          handleAuthFailure(favoriteResult.reason)
          setFavoritesError(true)
        }
        setFavoritesLoading(false)
      }
      if (historyID === historyRequest.current && !ctrl.signal.aborted) {
        if (historyResult.status === 'fulfilled') setHistory(historyResult.value.items)
        else if (!isAbort(historyResult.reason)) {
          handleAuthFailure(historyResult.reason)
          setHistoryError(true)
        }
        setHistoryLoading(false)
      }
    })
    return () => ctrl.abort()
  }, [handleAuthFailure])

  const refreshFavorites = useCallback(async () => {
    const id = ++favoritesRequest.current
    setFavoritesLoading(true)
    setFavoritesError(false)
    try {
      const response = await listFavorites()
      if (id === favoritesRequest.current) setFavorites(response.items)
    } catch (err) {
      if (id !== favoritesRequest.current || isAbort(err)) return
      handleAuthFailure(err)
      setFavoritesError(true)
    } finally {
      if (id === favoritesRequest.current) setFavoritesLoading(false)
    }
  }, [handleAuthFailure])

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
        const update = <T extends CatalogItem>(rows: T[]) =>
          rows.map((row) => (row.production_id === id ? { ...row, is_favorite: desired } : row))
        setItems(update)
        setHistory(update)
        setFavorites((current) => {
          const updated = update(current).filter((row) => desired || row.production_id !== id)
          if (desired && !updated.some((row) => row.production_id === id)) updated.push({ ...item, is_favorite: true })
          return updated
        })
        await refreshFavorites()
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
    [handleAuthFailure, refreshFavorites],
  )

  const removeHistory = useCallback(
    async (productionID: string) => {
      try {
        await deleteHistoryEntry(productionID)
        setHistory((current) => current.filter((item) => item.production_id !== productionID))
        setHistoryError(false)
      } catch (err) {
        if (isAbort(err)) return
        handleAuthFailure(err)
        setHistoryError(true)
      }
    },
    [handleAuthFailure],
  )

  const removeAllHistory = useCallback(async () => {
    try {
      await clearHistory()
      setHistory([])
      setHistoryError(false)
    } catch (err) {
      if (isAbort(err)) return
      handleAuthFailure(err)
      setHistoryError(true)
    }
  }, [handleAuthFailure])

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
        pendingFavorites={pendingFavorites}
        onToggleFavorite={(item) => void toggleFavorite(item)}
        onDeleteHistory={(productionID) => void removeHistory(productionID)}
        onClearHistory={() => void removeAllHistory()}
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
