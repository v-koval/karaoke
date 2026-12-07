import { apiFetch } from './client'
import type { CatalogItem } from './catalog'

export type FavoriteList = { items: CatalogItem[]; next_cursor: string | null }
export type HistoryItem = CatalogItem & { last_opened_at: string }
export type HistoryList = { items: HistoryItem[]; next_cursor: string | null }
export type HistoryOpen = { production_id: string; last_opened_at: string }

const favoritePath = (productionID: string) => `/v1/favorites/${encodeURIComponent(productionID)}`
const historyPath = (productionID: string) => `/v1/history/${encodeURIComponent(productionID)}`

export const listFavorites = (signal?: AbortSignal) => apiFetch<FavoriteList>('/v1/favorites', { signal })

export const addFavorite = (productionID: string, signal?: AbortSignal) =>
  apiFetch<void>(favoritePath(productionID), { method: 'PUT', signal })

export const removeFavorite = (productionID: string, signal?: AbortSignal) =>
  apiFetch<void>(favoritePath(productionID), { method: 'DELETE', signal })

export const listHistory = (signal?: AbortSignal) => apiFetch<HistoryList>('/v1/history', { signal })

export const recordHistoryOpen = (productionID: string, signal?: AbortSignal) =>
  apiFetch<HistoryOpen>(historyPath(productionID), { method: 'POST', signal })

export const deleteHistoryEntry = (productionID: string, signal?: AbortSignal) =>
  apiFetch<void>(historyPath(productionID), { method: 'DELETE', signal })

export const clearHistory = (signal?: AbortSignal) => apiFetch<void>('/v1/history', { method: 'DELETE', signal })
