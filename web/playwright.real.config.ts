import { defineConfig, devices } from '@playwright/test'

// Real-stack CPU acceptance (slow, manual/nightly): the browser drives the
// running Compose stack (API serving this UI, worker, PostgreSQL, MinIO).
// Nothing is mocked and no web server is started here. Required environment:
//   KARAOKE_REAL_URL             API/UI origin, e.g. http://localhost:18180
//   KARAOKE_REAL_ADMIN_EMAIL / KARAOKE_REAL_ADMIN_PASSWORD   first admin
//   KARAOKE_REAL_SOUNDFONT       path to FluidR3_GM.sf2 (outside git)
// Optional: KARAOKE_REAL_FIXTURES (default e2e/fixtures, from
// scripts/generate_fixtures.py), KARAOKE_REAL_PIPELINE_TIMEOUT_MS, FFPROBE.
// Projects: setup (SoundFont import) -> Chromium full pipeline for both
// fixtures -> Chromium participant flows (each republishes its package) ->
// Firefox and WebKit playback of the latest packages recorded.
const url = process.env.KARAOKE_REAL_URL
if (!url) throw new Error('KARAOKE_REAL_URL is required (see docs/operations.md, "Real acceptance")')

// Defense in depth for local runs: Playwright skips the page snapshot it
// otherwise writes into a failed test's error-context.md (page text there can
// include a displayed temporary password). test-results is never uploaded.
process.env.PLAYWRIGHT_NO_COPY_PROMPT ??= '1'

const launch = (env: string) => (process.env[env] ? { launchOptions: { executablePath: process.env[env] } } : {})

export default defineConfig({
  testDir: './e2e',
  outputDir: 'e2e/.output/real/test-results',
  fullyParallel: false,
  workers: 1,
  retries: 0,
  reporter: [['list']],
  timeout: 5 * 60_000,
  expect: { timeout: 15_000 },
  // Bounded actions: a missing control fails fast instead of waiting for the
  // long pipeline test timeout.
  // No trace, screenshot or video: these runs type the admin and generated
  // participant passwords, show a temporary password, post proof-of-work
  // nonces and load signed storage URLs, and every such artifact would record
  // them. Failures are diagnosed from the list reporter and the stack logs.
  use: {
    baseURL: url, trace: 'off', screenshot: 'off', video: 'off', actionTimeout: 30_000, navigationTimeout: 60_000,
  },
  projects: [
    { name: 'real-setup', testMatch: /real-setup\.spec\.ts/ },
    {
      name: 'real-chromium',
      testMatch: /real-pipeline\.spec\.ts/,
      dependencies: ['real-setup'],
      use: { ...devices['Desktop Chrome'], ...launch('PW_CHROMIUM_EXECUTABLE') },
    },
    {
      // Participant registration, latest-package playback, real staff
      // republication and account administration on the published packages.
      name: 'real-participant',
      testMatch: /real-participant\.spec\.ts/,
      dependencies: ['real-chromium'],
      use: { ...devices['Desktop Chrome'], ...launch('PW_CHROMIUM_EXECUTABLE') },
    },
    {
      name: 'real-firefox',
      testMatch: /real-player\.spec\.ts/,
      dependencies: ['real-participant'],
      use: { ...devices['Desktop Firefox'], ...launch('PW_FIREFOX_EXECUTABLE') },
    },
    {
      name: 'real-webkit',
      testMatch: /real-player\.spec\.ts/,
      dependencies: ['real-participant'],
      use: { ...devices['Desktop Safari'], ...launch('PW_WEBKIT_EXECUTABLE') },
    },
  ],
})
