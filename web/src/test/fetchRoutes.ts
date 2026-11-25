import { vi } from 'vitest'

export type RouteReply = { status: number; body?: unknown } | (() => Promise<Response> | Response)

export function json(status: number, body?: unknown): Response {
  return new Response(body === undefined ? null : JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

// stubFetch routes "METHOD /path" (path without query unless the key has one)
// to canned replies. Unknown routes answer 404 so tests fail loudly.
export function stubFetch(routes: Record<string, RouteReply | RouteReply[]>) {
  const queues = new Map(Object.entries(routes).map(([k, v]) => [k, Array.isArray(v) ? [...v] : [v]]))
  const mock = vi.fn(async (input: RequestInfo | URL, init: RequestInit = {}) => {
    const url = typeof input === 'string' ? input : input.toString()
    const method = (init.method ?? 'GET').toUpperCase()
    const key = queues.has(`${method} ${url}`) ? `${method} ${url}` : `${method} ${url.split('?')[0]}`
    const queue = queues.get(key)
    if (!queue || queue.length === 0) return json(404, { code: 'not_found', message: `no route ${key}` })
    const reply = queue.length > 1 ? queue.shift()! : queue[0]
    return typeof reply === 'function' ? reply() : json(reply.status, reply.body)
  })
  vi.stubGlobal('fetch', mock)
  return mock
}

export function callsTo(mock: ReturnType<typeof stubFetch>, method: string, path: string) {
  return mock.mock.calls.filter(
    ([url, init]) => String(url).split('?')[0] === path && ((init?.method ?? 'GET').toUpperCase() === method),
  )
}
