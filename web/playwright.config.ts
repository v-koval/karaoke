import { defineConfig, devices } from '@playwright/test'

// Browser E2E: the production build served by `vite preview`, with the
// /v1 API answered by an in-test fake (e2e/support/fakeApi.ts) and the video by
// e2e/support/storage-server.mjs through the preview proxy. Media
// fixtures are generated at runtime with FFmpeg into e2e/.output (ignored).
//
// Browsers come from `npx playwright install chromium firefox webkit`. To
// use an already installed browser instead, set PW_CHROMIUM_EXECUTABLE,
// PW_FIREFOX_EXECUTABLE or PW_WEBKIT_EXECUTABLE to its executable path.
const PORT = Number(process.env.E2E_PORT ?? 4173)
const STORAGE_PORT = Number(process.env.E2E_STORAGE_PORT ?? 4180)
const OUT = 'e2e/.output'

const launch = (env: string) => (process.env[env] ? { launchOptions: { executablePath: process.env[env] } } : {})

export default defineConfig({
  testDir: './e2e',
  testMatch: '**/*.spec.ts',
  // Real-stack acceptance specs run only with playwright.real.config.ts.
  testIgnore: '**/real-*.spec.ts',
  globalSetup: './e2e/global-setup.ts',
  outputDir: `${OUT}/test-results`,
  fullyParallel: true,
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 1 : 0,
  reporter: [['list']],
  timeout: 60_000,
  expect: { timeout: 10_000 },
  use: {
    baseURL: `http://localhost:${PORT}`,
    trace: 'retain-on-failure',
  },
  projects: [
    { name: 'chromium', use: { ...devices['Desktop Chrome'], ...launch('PW_CHROMIUM_EXECUTABLE') } },
    { name: 'firefox', use: { ...devices['Desktop Firefox'], ...launch('PW_FIREFOX_EXECUTABLE') } },
    { name: 'webkit', use: { ...devices['Desktop Safari'], ...launch('PW_WEBKIT_EXECUTABLE') } },
  ],
  webServer: [
    {
      // Package video route (302) and object storage stand-in; see the file.
      command: 'node e2e/support/storage-server.mjs',
      url: `http://127.0.0.1:${STORAGE_PORT}/healthz`,
      env: { E2E_STORAGE_PORT: String(STORAGE_PORT) },
      reuseExistingServer: !process.env.CI,
    },
    {
      command: `npx vite build --outDir ${OUT}/dist --emptyOutDir && npx vite preview --outDir ${OUT}/dist --port ${PORT} --strictPort`,
      url: `http://localhost:${PORT}`,
      env: { KARAOKE_API_PROXY: `http://127.0.0.1:${STORAGE_PORT}` },
      reuseExistingServer: !process.env.CI,
      timeout: 180_000,
    },
  ],
})
