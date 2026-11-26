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
const VIDEO = path.resolve(here, '..', '.output', 'final-5s.mp4')
const PORT = Number(process.env.E2E_STORAGE_PORT ?? 4180)
const VIDEO_ROUTE = /^\/v1\/packages\/[0-9a-f-]{36}\/files\/video\/final\.mp4$/

const server = http.createServer((req, res) => {
  const url = new URL(req.url ?? '/', `http://127.0.0.1:${PORT}`)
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
  if (url.pathname === '/storage/final.mp4' && Date.now() > exp) {
    res.writeHead(403, { 'Content-Type': 'application/xml' })
    res.end('<Error><Code>AccessDenied</Code><Message>Request has expired</Message></Error>')
    return
  }
  if ((req.method === 'GET' || req.method === 'HEAD') && url.pathname === '/storage/final.mp4' && existsSync(VIDEO)) {
    const data = readFileSync(VIDEO)
    const headers = { 'Content-Type': 'video/mp4', 'Accept-Ranges': 'bytes', 'Cache-Control': 'no-store' }
    const m = /^bytes=(\d*)-(\d*)$/.exec(req.headers.range ?? '')
    if (!m) {
      res.writeHead(200, { ...headers, 'Content-Length': data.length })
      res.end(req.method === 'HEAD' ? undefined : data)
      return
    }
    const start = m[1] ? Number(m[1]) : Math.max(0, data.length - Number(m[2]))
    const end = m[1] && m[2] ? Math.min(Number(m[2]), data.length - 1) : data.length - 1
    if (start >= data.length || start > end) {
      res.writeHead(416, { 'Content-Range': `bytes */${data.length}` })
      res.end()
      return
    }
    res.writeHead(206, { ...headers, 'Content-Range': `bytes ${start}-${end}/${data.length}`, 'Content-Length': end - start + 1 })
    res.end(req.method === 'HEAD' ? undefined : data.subarray(start, end + 1))
    return
  }
  res.writeHead(404, { 'Content-Type': 'application/json' })
  res.end(JSON.stringify({ code: 'not_found', message: 'Not found' }))
})

server.listen(PORT, '127.0.0.1', () => console.log(`e2e storage on http://127.0.0.1:${PORT}`))
