import type { AccompanimentMode } from '../accompaniment'
import { apiFetch } from './client'
import type { Language, SignedUrl } from './productions'

export type CatalogItem = {
  production_id: string
  title: string
  artist: string
  language: Language
  duration_ms: number
  accompaniment_mode: AccompanimentMode
  published_at: string
  is_favorite: boolean
}

export type CatalogResponse = { items: CatalogItem[]; next_cursor: string | null }
export type CatalogSort = 'newest' | 'title' | 'artist'
export type CatalogQuery = {
  q?: string
  language?: '' | Language
  accompaniment_mode?: '' | AccompanimentMode
  sort?: CatalogSort
  cursor?: string
  limit?: number
}
export type PlayerDescriptor = Omit<CatalogItem, 'is_favorite' | 'published_at'> & {
  package_id: string
  video: SignedUrl
  words: SignedUrl
  /** Present for packages that publish the original track. */
  original?: SignedUrl
  /** Present for visualizer packages with browser-drawn wave data. */
  waves?: SignedUrl
}

export function listCatalog(query: CatalogQuery = {}, signal?: AbortSignal): Promise<CatalogResponse> {
  const params = new URLSearchParams({
    q: query.q ?? '',
    language: query.language ?? '',
    accompaniment_mode: query.accompaniment_mode ?? '',
    sort: query.sort ?? 'newest',
    limit: String(query.limit ?? 24),
  })
  if (query.cursor) params.set('cursor', query.cursor)
  return apiFetch<CatalogResponse>(`/v1/catalog?${params.toString()}`, { signal })
}

export function getCatalogPlayer(productionID: string, signal?: AbortSignal): Promise<PlayerDescriptor> {
  return apiFetch<PlayerDescriptor>(`/v1/catalog/${encodeURIComponent(productionID)}/player`, { signal })
}
