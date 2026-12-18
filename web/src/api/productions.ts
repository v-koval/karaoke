import { ApiError, apiFetch } from './client'

// Shapes mirror internal/productions/model.go.

export type ProductionStatus =
  | 'uploaded'
  | 'processing'
  | 'needs_editing'
  | 'rendering'
  | 'published'
  | 'failed'
  | 'cancelled'

export type Language = 'ru' | 'en'

export interface Production {
  id: string
  title: string
  artist: string
  language: Language
  status: ProductionStatus
  created_by: string
  source_id: string | null
  created_at: string
  updated_at: string
  /** Set while an admin has taken the production out of the participant catalog. */
  unpublished_at: string | null
  /** Whether any package was published; with unpublished_at null it is in the catalog. */
  has_packages: boolean
}

/** Whether participants see the production in their catalog. */
export function inCatalog(p: Pick<Production, 'has_packages' | 'unpublished_at'>): boolean {
  return p.has_packages && !p.unpublished_at
}

export interface CreateProductionInput {
  /** Client-generated UUID: a retried create returns the same production. */
  id?: string
  title: string
  artist: string
  language: Language
}

export interface UploadRequest {
  filename: string
  content_type: string
  size: number
}

/** Presigned direct PUT. Headers are signed and must be sent verbatim. */
export interface UploadTicket {
  production_id: string
  key: string
  method: string
  url: string
  headers: Record<string, string>
  expires_at: string
}

export interface CompleteResult {
  job: { id: string; status?: string; kind?: string }
  source: { id: string }
  created: boolean
}

/** Source extensions the API accepts (internal/productions/service.go allowedExts). */
export const SOURCE_EXTENSIONS = ['.mp3', '.wav', '.flac', '.ogg', '.m4a', '.mp4', '.mkv', '.webm'] as const

const base = '/v1/productions'
const at = (id: string) => `${base}/${encodeURIComponent(id)}`

export async function listProductions(signal?: AbortSignal): Promise<Production[]> {
  const res = await apiFetch<{ items: Production[] }>(base, { signal })
  return res.items
}

export function getProduction(id: string, signal?: AbortSignal): Promise<Production> {
  return apiFetch<Production>(at(id), { signal })
}

/** Admin: hides a published production from participants; everything is kept. */
export function unpublishProduction(id: string, signal?: AbortSignal): Promise<Production> {
  return apiFetch<Production>(`${at(id)}/unpublish`, { method: 'POST', signal })
}

/** Admin: returns an unpublished production to the participant catalog. */
export function republishProduction(id: string, signal?: AbortSignal): Promise<Production> {
  return apiFetch<Production>(`${at(id)}/republish`, { method: 'POST', signal })
}

/** Admin: deletes a production that is not in the catalog, with all its data and files. */
export function deleteProduction(id: string, signal?: AbortSignal): Promise<void> {
  return apiFetch<void>(at(id), { method: 'DELETE', signal })
}

export function createProduction(input: CreateProductionInput, signal?: AbortSignal): Promise<Production> {
  return apiFetch<Production>(base, { method: 'POST', body: JSON.stringify(input), signal })
}

export function requestSourceUpload(id: string, req: UploadRequest, signal?: AbortSignal): Promise<UploadTicket> {
  return apiFetch<UploadTicket>(`${at(id)}/source-upload`, { method: 'POST', body: JSON.stringify(req), signal })
}

export function completeSourceUpload(id: string, key: string, signal?: AbortSignal): Promise<CompleteResult> {
  return apiFetch<CompleteResult>(`${at(id)}/source-complete`, { method: 'POST', body: JSON.stringify({ key }), signal })
}

// Browsers refuse to let scripts set these; XHR derives Content-Length from
// the body, which matches the signed declared size.
const FORBIDDEN_HEADERS = new Set([
  'accept-charset', 'accept-encoding', 'access-control-request-headers', 'access-control-request-method',
  'connection', 'content-length', 'cookie', 'date', 'dnt', 'expect', 'host', 'keep-alive', 'origin',
  'referer', 'te', 'trailer', 'transfer-encoding', 'upgrade', 'via',
])

function settable(name: string): boolean {
  const n = name.toLowerCase()
  return !FORBIDDEN_HEADERS.has(n) && !n.startsWith('proxy-') && !n.startsWith('sec-')
}

export interface PutOptions {
  onProgress?: (percent: number) => void
  signal?: AbortSignal
}

/** PUTs the file straight to object storage with the ticket's signed headers. */
export function putSource(ticket: UploadTicket, file: Blob, opts: PutOptions = {}): Promise<void> {
  return new Promise((resolve, reject) => {
    if (opts.signal?.aborted) {
      reject(new DOMException('Upload aborted', 'AbortError'))
      return
    }
    const xhr = new XMLHttpRequest()
    const onAbort = () => xhr.abort()
    const done = () => opts.signal?.removeEventListener('abort', onAbort)
    xhr.open(ticket.method || 'PUT', ticket.url)
    for (const [name, value] of Object.entries(ticket.headers ?? {})) {
      if (settable(name)) xhr.setRequestHeader(name, value)
    }
    xhr.upload.addEventListener('progress', (ev) => {
      if (ev.lengthComputable && ev.total > 0) opts.onProgress?.(Math.min(100, Math.floor((ev.loaded / ev.total) * 100)))
    })
    xhr.addEventListener('load', () => {
      done()
      if (xhr.status >= 200 && xhr.status < 300) resolve()
      else reject(new ApiError(xhr.status, 'storage_rejected', 'Object storage rejected the upload'))
    })
    xhr.addEventListener('error', () => {
      done()
      reject(new ApiError(0, 'network_error', 'Upload connection failed'))
    })
    xhr.addEventListener('abort', () => {
      done()
      reject(new DOMException('Upload aborted', 'AbortError'))
    })
    opts.signal?.addEventListener('abort', onAbort)
    xhr.send(file)
  })
}

export type ProductionPatch = Partial<CreateProductionInput>

/** PATCH /v1/productions/{id}: title, artist and language only. */
export function updateProduction(id: string, patch: ProductionPatch, signal?: AbortSignal): Promise<Production> {
  return apiFetch<Production>(at(id), { method: 'PATCH', body: JSON.stringify(patch), signal })
}

export interface SignedUrl {
  url: string
  expires_at: string
}

/** A short-lived signed GET of the production's original source (owner editor or admin). */
export function getSourceUrl(id: string, signal?: AbortSignal): Promise<SignedUrl> {
  return apiFetch<SignedUrl>(`${at(id)}/source-url`, { signal })
}

// ---- covers (internal/productions cover.go) ----

export const COVER_TYPES = ['image/jpeg', 'image/png'] as const
export const MAX_COVER_BYTES = 10 * 1024 * 1024

export interface Cover {
  id: string
  production_id: string
  mime: 'image/jpeg' | 'image/png'
  size_bytes: number
  sha256: string
  width: number
  height: number
  created_at: string
}

/** Where a found (searched) cover came from; absent for uploaded covers. */
export interface CoverSource {
  source: string
  title: string
  credit: string
  license: string
  landing_url: string
}

export interface ListedCover extends Cover {
  /** Signed GET for previews; expires like other signed URLs. */
  url: string
  expires_at: string
  source?: CoverSource
}

export async function listCovers(id: string, signal?: AbortSignal): Promise<ListedCover[]> {
  const res = await apiFetch<{ items: ListedCover[] }>(`${at(id)}/covers`, { signal })
  return res.items
}

export function requestCoverUpload(id: string, req: { content_type: string; size: number }, signal?: AbortSignal): Promise<UploadTicket> {
  return apiFetch<UploadTicket>(`${at(id)}/cover-upload`, { method: 'POST', body: JSON.stringify(req), signal })
}

export function completeCoverUpload(id: string, key: string, signal?: AbortSignal): Promise<{ cover: Cover; created: boolean }> {
  return apiFetch<{ cover: Cover; created: boolean }>(`${at(id)}/cover-complete`, { method: 'POST', body: JSON.stringify({ key }), signal })
}
