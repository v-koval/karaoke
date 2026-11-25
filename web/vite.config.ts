import react from '@vitejs/plugin-react'
import { defineConfig } from 'vitest/config'

// Development: `npm run dev` serves the SPA on Vite's port and proxies the API
// to the Go server on localhost:8080. Production: `npm run build` writes
// web/dist, which the Go API serves itself (WEB_DIST).
export default defineConfig({
  plugins: [react()],
  server: {
    proxy: {
      '/v1': 'http://localhost:8080',
      '/healthz': 'http://localhost:8080',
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
