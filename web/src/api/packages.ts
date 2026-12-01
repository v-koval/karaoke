import { apiFetch } from './client'
import type { Manifest } from '../editor/types'
import type { SignedUrl } from './productions'

// Shapes mirror internal/packages/model.go (Package, RenderRequest,
// RenderResult, JobRef). Every route is staff-only (owner editor or admin);
// errors arrive as ApiError (401/403/404/409/422/500). Package code never
// touches the production's source URL: media and lyrics come from the
// package's manifest-listed files.

interface PackageBase {
  id: string
  production_id: string
  revision_id: string
  version: number
  render_config_hash: string
  duration_ms: number
  created_by: string
  created_at: string
  /** Included by GET /v1/packages/{id} only. */
  manifest?: Manifest
}

export interface SynthPackage extends PackageBase {
  accompaniment_mode: 'synth'
  soundfont_id: string
}

export interface SeparatedPackage extends PackageBase {
  accompaniment_mode: 'demucs_no_vocals'
  soundfont_id?: never
}

export type Package = SynthPackage | SeparatedPackage

export interface SynthRenderRequest {
  accompaniment_mode: 'synth'
  soundfont_id: string
  reviewed: boolean
  allow_empty_score: boolean
}

export interface SeparatedRenderRequest {
  accompaniment_mode: 'demucs_no_vocals'
  reviewed: boolean
  allow_empty_score: false
  soundfont_id?: never
}

export type RenderRequest = SynthRenderRequest | SeparatedRenderRequest

// Kept only so the existing synth-only UI compiles until Task 10 migrates it.
interface LegacySynthRenderRequest {
  soundfont_id: string
  reviewed: boolean
  allow_empty_score: boolean
  accompaniment_mode?: never
}

export interface RenderJobRef {
  id: string
  production_id: string
  revision_id: string
  kind: string
  status: string
  input_hash: string
  created_at: string
}

/** Either the (new or already active) render job, or the package already published for this configuration. */
export interface RenderResult {
  job: RenderJobRef | null
  package: Package | null
  created: boolean
  render_config_hash: string
}

export const VIDEO_PATH = 'video/final.mp4'
export const WORDS_PATH = 'lyrics/words.json'

const enc = encodeURIComponent

export async function listPackages(productionId: string, signal?: AbortSignal): Promise<Package[]> {
  const res = await apiFetch<{ items: Package[] }>(`/v1/productions/${enc(productionId)}/packages`, { signal })
  return res.items
}

export function getPackage(id: string, signal?: AbortSignal): Promise<Package> {
  return apiFetch<Package>(`/v1/packages/${enc(id)}`, { signal })
}

/** Requests the render (and publication) of the production's current revision. */
export function renderRevision(revisionId: string, req: RenderRequest, signal?: AbortSignal): Promise<RenderResult>
export function renderRevision(revisionId: string, req: LegacySynthRenderRequest, signal?: AbortSignal): Promise<RenderResult>
export function renderRevision(
  revisionId: string,
  req: RenderRequest | LegacySynthRenderRequest,
  signal?: AbortSignal,
): Promise<RenderResult> {
  return apiFetch<RenderResult>(`/v1/revisions/${enc(revisionId)}/render`, {
    method: 'POST',
    body: JSON.stringify(req),
    signal,
  })
}

/**
 * Same-origin URL of one manifest-listed package file; the API answers with a
 * redirect to a short-lived signed URL.
 */
export function packageFileUrl(id: string, path: string): string {
  return `/v1/packages/${enc(id)}/files/${path.split('/').map(enc).join('/')}`
}

/**
 * A short-lived signed URL of one manifest-listed package file, resolved
 * through the authenticated JSON route. Media elements get this URL rather
 * than the API path, because some engines send media requests without the
 * session cookie.
 */
export function getPackageFileSignedUrl(id: string, path: string, signal?: AbortSignal): Promise<SignedUrl> {
  return apiFetch<SignedUrl>(`/v1/packages/${enc(id)}/file-url/${path.split('/').map(enc).join('/')}`, { signal })
}

/** Streamed ZIP of the whole package. */
export function packageDownloadUrl(id: string): string {
  return `/v1/packages/${enc(id)}/download`
}

/** The lyrics document of a package (lyrics/words.json), unvalidated. */
export function getPackageWords(id: string, signal?: AbortSignal): Promise<unknown> {
  return apiFetch<unknown>(packageFileUrl(id, WORDS_PATH), { signal })
}

/** The package a succeeded render_package job published (job output published_package_id). */
export function publishedPackageId(job: { output: unknown }): string | null {
  const out = job.output
  if (!out || typeof out !== 'object') return null
  const id = (out as Record<string, unknown>).published_package_id
  return typeof id === 'string' && id ? id : null
}
