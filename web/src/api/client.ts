// Typed same-origin API client. Sessions live in the HttpOnly karaoke_session
// cookie; localStorage/sessionStorage never hold authentication data.

export class ApiError extends Error {
  constructor(
    public status: number,
    public code: string,
    message: string,
    public fields?: unknown,
    /** The whole problem body, e.g. current_version on a 409 conflict. */
    public details: Record<string, unknown> = {},
    /** Delay in seconds from a syntactically valid Retry-After header. */
    public retryAfterSeconds?: number,
  ) {
    super(message)
    this.name = 'ApiError'
  }
}

export const CSRF_COOKIE = 'karaoke_csrf'
export const CSRF_HEADER = 'X-CSRF-Token'

/** Reads the (non-HttpOnly) CSRF cookie the server set at login. */
export function csrfToken(): string {
  for (const part of document.cookie.split(';')) {
    const eq = part.indexOf('=')
    if (eq < 0 || part.slice(0, eq).trim() !== CSRF_COOKIE) continue
    const raw = part.slice(eq + 1).trim()
    try {
      return decodeURIComponent(raw)
    } catch {
      return raw
    }
  }
  return ''
}

export type ApiInit = RequestInit & {
  /** Send X-CSRF-Token on mutations (default true). Only login opts out. */
  csrf?: boolean
}

const SAFE_METHODS = new Set(['GET', 'HEAD', 'OPTIONS'])

function retryAfterSeconds(response: Response): number | undefined {
  const value = response.headers.get('Retry-After')
  if (value === null || !/^[0-9]+$/.test(value)) return undefined
  const seconds = Number(value)
  return Number.isSafeInteger(seconds) ? seconds : undefined
}

export function isAbort(err: unknown): boolean {
  return err instanceof DOMException && err.name === 'AbortError'
}

export async function apiFetch<T>(path: string, init: ApiInit = {}): Promise<T> {
  const { csrf = true, ...rest } = init
  const method = (rest.method ?? 'GET').toUpperCase()
  const headers = new Headers(rest.headers)
  if (typeof rest.body === 'string') headers.set('Content-Type', 'application/json')
  headers.set('Accept', 'application/json')
  if (csrf && !SAFE_METHODS.has(method)) headers.set(CSRF_HEADER, csrfToken())

  let response: Response
  try {
    response = await fetch(path, { ...rest, method, headers, credentials: 'same-origin' })
  } catch (err) {
    if (isAbort(err)) throw err
    throw new ApiError(0, 'network_error', 'Network request failed')
  }

  const text = response.status === 204 ? '' : await response.text()
  let data: unknown = undefined
  if (text) {
    try {
      data = JSON.parse(text)
    } catch {
      data = undefined
    }
  }
  if (!response.ok) {
    const problem = (data && typeof data === 'object' ? data : {}) as Record<string, unknown>
    throw new ApiError(
      response.status,
      typeof problem.code === 'string' ? problem.code : 'http_error',
      typeof problem.message === 'string' ? problem.message : response.statusText || `HTTP ${response.status}`,
      problem.fields,
      problem,
      retryAfterSeconds(response),
    )
  }
  return data as T
}
