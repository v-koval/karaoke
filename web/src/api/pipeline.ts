import { ApiError, apiFetch } from './client'
import type { Job } from './jobs'

// Shapes mirror internal/productions (PipelineOptions, ReprocessInput, RecognizedLyrics).

export interface ModelChoice {
  default: string
  allowed: string[]
}

export interface PipelineOptions {
  whisper_model: ModelChoice
  demucs_model: ModelChoice
  score_transcriber: ModelChoice
}

export interface ReprocessRequest {
  whisper_model: string
  demucs_model: string
  score_transcriber: string
  keep_lyrics: boolean
}

function isChoice(v: unknown): v is ModelChoice {
  const c = v as ModelChoice | null
  return !!c && typeof c.default === 'string' && Array.isArray(c.allowed) && c.allowed.every((m) => typeof m === 'string')
}

export async function getPipelineOptions(signal?: AbortSignal): Promise<PipelineOptions> {
  const o = await apiFetch<PipelineOptions>('/v1/pipeline/options', { signal })
  if (!o || !isChoice(o.whisper_model) || !isChoice(o.demucs_model) || !isChoice(o.score_transcriber)) {
    throw new Error('Malformed pipeline options')
  }
  return o
}

export function reprocessProduction(productionId: string, body: ReprocessRequest): Promise<Job> {
  return apiFetch<Job>(`/v1/productions/${encodeURIComponent(productionId)}/reprocess`, {
    method: 'POST',
    body: JSON.stringify(body),
  })
}

/** The recognized text of the latest keep-lyrics reprocess, or null when there is none. */
export async function getRecognizedLyrics(productionId: string, signal?: AbortSignal): Promise<string | null> {
  try {
    const res = await apiFetch<{ text?: unknown }>(`/v1/productions/${encodeURIComponent(productionId)}/recognized-lyrics`, { signal })
    return typeof res?.text === 'string' && res.text.trim() !== '' ? res.text : null
  } catch (err) {
    if (err instanceof ApiError && err.status === 404) return null
    throw err
  }
}
