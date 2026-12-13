import { apiFetch } from './client'
import type { Cover, CoverSource } from './productions'

// Shapes mirror internal/imagesearch. The server takes the title and artist
// from the production and fetches every thumbnail itself (data: URLs), so the
// browser never contacts the image sources.

export type { CoverSource } from './productions'

export interface BackgroundCandidate {
  token: string
  source: 'coverartarchive' | 'deezer' | 'openverse'
  thumbnail: string
  width: number
  height: number
  title: string
  credit: string
  license: string
  landing_url: string
}

export interface BackgroundResults {
  album: BackgroundCandidate[]
  by_title: BackgroundCandidate[]
}

export interface PickResult {
  cover: Cover
  created: boolean
  source: CoverSource
}

const SOURCE_LABELS: Record<string, string> = {
  coverartarchive: 'Cover Art Archive',
  deezer: 'Deezer',
  openverse: 'Openverse',
}

/** Human name of an image source (falls back to the raw code). */
export const sourceLabel = (source: string): string => SOURCE_LABELS[source] ?? source

const at = (id: string) => `/v1/productions/${encodeURIComponent(id)}`

export async function imageSearchEnabled(signal?: AbortSignal): Promise<boolean> {
  const res = await apiFetch<{ enabled?: unknown }>('/v1/image-search/status', { signal })
  return res?.enabled === true
}

export async function searchBackgrounds(productionId: string, signal?: AbortSignal): Promise<BackgroundResults> {
  const res = await apiFetch<Partial<BackgroundResults>>(`${at(productionId)}/background-search`, {
    method: 'POST',
    body: '{}',
    signal,
  })
  return {
    album: Array.isArray(res?.album) ? res.album : [],
    by_title: Array.isArray(res?.by_title) ? res.by_title : [],
  }
}

export function pickBackground(productionId: string, token: string, signal?: AbortSignal): Promise<PickResult> {
  return apiFetch<PickResult>(`${at(productionId)}/background-pick`, {
    method: 'POST',
    body: JSON.stringify({ token }),
    signal,
  })
}
