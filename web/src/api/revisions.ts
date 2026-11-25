import { apiFetch } from './client'
import type { Lyrics, Score, Visualizer } from '../editor/types'

// Shapes mirror internal/revisions/model.go. Revisions are immutable: a save
// creates a child of the production's current revision.

export interface RevisionSummary {
  id: string
  production_id: string
  number: number
  version: number
  parent_id: string | null
  base_version: number | null
  change_summary: string
  created_by: string
  created_at: string
  current: boolean
  published: boolean
}

export interface Revision extends RevisionSummary {
  score: Score
  lyrics: Lyrics
  visualizer: Visualizer
}

export interface ChildInput {
  base_version: number
  score: Score
  lyrics: Lyrics
  visualizer: Visualizer
  change_summary: string
}

/** One validation failure as reported by the API (internal/contracts FieldError). */
export interface FieldError {
  document: string
  path: string
  message: string
}

export async function listRevisions(productionId: string, signal?: AbortSignal): Promise<RevisionSummary[]> {
  const res = await apiFetch<{ items: RevisionSummary[] }>(`/v1/productions/${encodeURIComponent(productionId)}/revisions`, { signal })
  return res.items
}

export function getRevision(id: string, signal?: AbortSignal): Promise<Revision> {
  return apiFetch<Revision>(`/v1/revisions/${encodeURIComponent(id)}`, { signal })
}

export function createChildRevision(parentId: string, input: ChildInput, signal?: AbortSignal): Promise<Revision> {
  return apiFetch<Revision>(`/v1/revisions/${encodeURIComponent(parentId)}/children`, {
    method: 'POST',
    body: JSON.stringify(input),
    signal,
  })
}
