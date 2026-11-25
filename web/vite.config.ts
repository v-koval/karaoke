import react from '@vitejs/plugin-react'
import { defineConfig } from 'vitest/config'

// Development: `npm run dev` serves the SPA on Vite's port and proxies the API
// to the Go server on localhost:8080. Production: `npm run build` writes
// web/dist, which the Go API serves itself (WEB_DIST). `vite preview` uses the
// same proxy; the browser E2E points it at its stand-in (KARAOKE_API_PROXY).
declare const process: { env: Record<string, string | undefined> }
const api = process.env.KARAOKE_API_PROXY || 'http://localhost:8080'

export default defineConfig({
  plugins: [react()],
  server: {
    proxy: {
      '/v1': api,
      '/healthz': api,
    },
  },
  test: {
    environment: 'jsdom',
    include: ['src/**/*.test.ts?(x)'],
    setupFiles: ['./vitest.setup.ts'],
    restoreMocks: true,
    unstubGlobals: true,
  },
})
