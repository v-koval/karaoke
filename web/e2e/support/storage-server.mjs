// Stand-in for the API's package file route and object storage, for E2E only.
//
// Browsers do not reliably play media answered by Playwright request
// interception (WebKit refuses it), so the video takes the real network path
// the product uses: `vite preview` proxies /v1 here (KARAOKE_API_PROXY), the
// package file route answers 302 to a "signed" storage URL on another origin,
// and storage serves the generated MP4 with byte ranges. Every other /v1 call
// is answered in the browser by e2e/support/fakeApi.ts.
import { existsSync, readFileSync } from 'node:fs'
import http from 'node:http'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const here = path.dirname(fileURLToPath(import.meta.url))
// Versioned name: the fixture's encoding (keyframe every second) is part of it.
const VIDEO = path.resolve(here, '..', '.output', 'final-5s-k1.mp4')
// The audio-only original track of packages that publish one (media.ts).
const ORIGINAL = path.resolve(here, '..', '.output', 'original-5s.wav')
// Storage objects served with byte ranges: path -> [file, content type].
const MEDIA = new Map([
  ['/storage/final.mp4', [VIDEO, 'video/mp4']],
  ['/storage/original.wav', [ORIGINAL, 'audio/wav']],
])
const PORT = Number(process.env.E2E_STORAGE_PORT ?? 4180)
const VIDEO_ROUTE = /^\/v1\/packages\/[0-9a-f-]{36}\/files\/video\/final\.mp4$/

// Per-test behaviour keyed by the URL's `t` token (tests run in parallel):
// `chunk`/`delay` serve ranges in small slow pieces so the browser keeps
// requesting during playback, `revoke` refuses URLs whose `n` <= the value.
const controls = new Map()

const server = http.createServer((req, res) => {
  const url = new URL(req.url ?? '/', `http://127.0.0.1:${PORT}`)
  if (req.method === 'POST' && url.pathname === '/control') {
    const token = url.searchParams.get('t') ?? ''
    const c = controls.get(token) ?? { chunk: 0, delay: 0, revoked: 0 }
    for (const k of ['chunk', 'delay', 'revoked']) if (url.searchParams.has(k)) c[k] = Number(url.searchParams.get(k))
    controls.set(token, c)
    res.writeHead(204)
    res.end()
    return
  }
  const control = controls.get(url.searchParams.get('t') ?? '')
  if (url.pathname === '/storage/final.mp4' && control && Number(url.searchParams.get('n') ?? 0) <= control.revoked) {
    res.writeHead(403, { 'Content-Type': 'application/xml' })
    res.end('<Error><Code>AccessDenied</Code><Message>Request has been revoked</Message></Error>')
    return
  }
  // An "original track" that is not media at all: the player must fall back.
  if (req.method === 'GET' && url.pathname === '/storage/broken.wav') {
    res.writeHead(200, { 'Content-Type': 'audio/wav', 'Cache-Control': 'no-store' })
    res.end('this is not a wave file')
    return
  }
  if (req.method === 'GET' && url.pathname === '/healthz') {
    res.writeHead(200, { 'Content-Type': 'text/plain' })
    res.end('ok')
    return
  }
  if (req.method === 'GET' && VIDEO_ROUTE.test(url.pathname)) {
    res.writeHead(302, { Location: `http://127.0.0.1:${PORT}/storage/final.mp4?X-Amz-Signature=e2e`, 'Cache-Control': 'no-store' })
    res.end()
    return
  }
  // Like a presigned URL: refused once its expiry (ms since epoch) has passed.
  const exp = Number(url.searchParams.get('exp') ?? Infinity)
  const media = MEDIA.get(url.pathname)
  if (media && Date.now() > exp) {
    res.writeHead(403, { 'Content-Type': 'application/xml' })
    res.end('<Error><Code>AccessDenied</Code><Message>Request has expired</Message></Error>')
    return
  }
  if ((req.method === 'GET' || req.method === 'HEAD') && media && existsSync(media[0])) {
    const data = readFileSync(media[0])
    const headers = { 'Content-Type': media[1], 'Accept-Ranges': 'bytes', 'Cache-Control': 'no-store' }
    const m = /^bytes=(\d*)-(\d*)$/.exec(req.headers.range ?? '')
    if (!m) {
      res.writeHead(200, { ...headers, 'Content-Length': data.length })
      res.end(req.method === 'HEAD' ? undefined : data)
      return
    }
    const start = m[1] ? Number(m[1]) : Math.max(0, data.length - Number(m[2]))
    let end = m[1] && m[2] ? Math.min(Number(m[2]), data.length - 1) : data.length - 1
    if (control && control.chunk > 0) end = Math.min(end, start + control.chunk - 1)
    if (start >= data.length || start > end) {
      res.writeHead(416, { 'Content-Range': `bytes */${data.length}` })
      res.end()
      return
    }
    const send = () => {
      res.writeHead(206, { ...headers, 'Content-Range': `bytes ${start}-${end}/${data.length}`, 'Content-Length': end - start + 1 })
      res.end(req.method === 'HEAD' ? undefined : data.subarray(start, end + 1))
    }
    if (control && control.delay > 0) setTimeout(send, control.delay)
    else send()
    return
  }
  res.writeHead(404, { 'Content-Type': 'application/json' })
  res.end(JSON.stringify({ code: 'not_found', message: 'Not found' }))
})

server.listen(PORT, '127.0.0.1', () => console.log(`e2e storage on http://127.0.0.1:${PORT}`))
