import { apiFetch } from './client'

// Shapes mirror internal/lyricsref. The server takes the title and artist from
// the production; the client only sends a duration hint used for ordering.

export interface LyricsCandidate {
  track: string
  artist: string
  album: string
  duration_ms: number | null
  plain_lyrics: string
}

export async function lyricsSearchEnabled(signal?: AbortSignal): Promise<boolean> {
  const res = await apiFetch<{ enabled?: unknown }>('/v1/lyrics-search/status', { signal })
  return res?.enabled === true
}

export async function searchLyrics(productionId: string, durationMs: number, signal?: AbortSignal): Promise<LyricsCandidate[]> {
  const hint = Number.isInteger(durationMs) && durationMs > 0 ? `?duration_ms=${durationMs}` : ''
  const res = await apiFetch<{ candidates?: LyricsCandidate[] }>(
    `/v1/productions/${encodeURIComponent(productionId)}/lyrics-search${hint}`,
    { signal },
  )
  return Array.isArray(res?.candidates) ? res.candidates : []
}
