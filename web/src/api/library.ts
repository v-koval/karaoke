import { apiFetch } from './client'
import type { CatalogItem } from './catalog'

export type FavoriteList = { items: CatalogItem[]; next_cursor: string | null }
export type HistoryItem = CatalogItem & { last_opened_at: string }
export type HistoryList = { items: HistoryItem[]; next_cursor: string | null }
export type HistoryOpen = { production_id: string; last_opened_at: string }
export type LibraryQuery = { cursor?: string; limit?: number }

const favoritePath = (productionID: string) => `/v1/favorites/${encodeURIComponent(productionID)}`
const historyPath = (productionID: string) => `/v1/history/${encodeURIComponent(productionID)}`

function listPath(base: string, query: LibraryQuery): string {
  const params = new URLSearchParams()
  if (query.limit !== undefined) params.set('limit', String(query.limit))
  if (query.cursor) params.set('cursor', query.cursor)
  const encoded = params.toString()
  return encoded ? `${base}?${encoded}` : base
}

export const listFavorites = (query: LibraryQuery = {}, signal?: AbortSignal) =>
  apiFetch<FavoriteList>(listPath('/v1/favorites', query), { signal })

export const addFavorite = (productionID: string, signal?: AbortSignal) =>
  apiFetch<void>(favoritePath(productionID), { method: 'PUT', signal })

export const removeFavorite = (productionID: string, signal?: AbortSignal) =>
  apiFetch<void>(favoritePath(productionID), { method: 'DELETE', signal })

export const listHistory = (query: LibraryQuery = {}, signal?: AbortSignal) =>
  apiFetch<HistoryList>(listPath('/v1/history', query), { signal })

export const recordHistoryOpen = (productionID: string, signal?: AbortSignal) =>
  apiFetch<HistoryOpen>(historyPath(productionID), { method: 'POST', signal })

export const deleteHistoryEntry = (productionID: string, signal?: AbortSignal) =>
  apiFetch<void>(historyPath(productionID), { method: 'DELETE', signal })

export const clearHistory = (signal?: AbortSignal) => apiFetch<void>('/v1/history', { method: 'DELETE', signal })
