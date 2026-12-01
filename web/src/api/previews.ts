import { apiFetch } from './client'
import type { SignedUrl } from './productions'

// Shapes mirror internal/packages/model.go.

export interface SoundFont {
  id: string
  name: string
  version: string
  license_text: string
  sha256: string
  size_bytes: number
  created_by: string
  created_at: string
}

export interface SynthPreviewRequest {
  start_ms: number
  end_ms: number
  accompaniment_mode: 'synth'
  soundfont_id: string
}

export interface SeparatedPreviewRequest {
  start_ms: number
  end_ms: number
  accompaniment_mode: 'demucs_no_vocals'
  soundfont_id?: never
}

export type PreviewRequest = SynthPreviewRequest | SeparatedPreviewRequest

// Kept only so the existing synth-only UI compiles until Task 9 migrates it.
interface LegacySynthPreviewRequest {
  start_ms: number
  end_ms: number
  soundfont_id: string
  accompaniment_mode?: never
}

export interface PreviewResult {
  job: { id: string; status: string; kind?: string; production_id?: string; revision_id?: string }
  created: boolean
}

/** Longest preview range the API accepts (packages.MaxPreviewMS). */
export const MAX_PREVIEW_MS = 30_000

export async function listSoundFonts(signal?: AbortSignal): Promise<SoundFont[]> {
  const res = await apiFetch<{ items: SoundFont[] }>('/v1/soundfonts', { signal })
  return res.items
}

export function requestPreview(revisionId: string, req: PreviewRequest, signal?: AbortSignal): Promise<PreviewResult>
export function requestPreview(revisionId: string, req: LegacySynthPreviewRequest, signal?: AbortSignal): Promise<PreviewResult>
export function requestPreview(
  revisionId: string,
  req: PreviewRequest | LegacySynthPreviewRequest,
  signal?: AbortSignal,
): Promise<PreviewResult> {
  return apiFetch<PreviewResult>(`/v1/revisions/${encodeURIComponent(revisionId)}/previews`, {
    method: 'POST',
    body: JSON.stringify(req),
    signal,
  })
}

/** Signed audio URL of a succeeded render_preview job (409 otherwise). */
export function getPreviewUrl(jobId: string, signal?: AbortSignal): Promise<SignedUrl> {
  return apiFetch<SignedUrl>(`/v1/jobs/${encodeURIComponent(jobId)}/preview-url`, { signal })
}
