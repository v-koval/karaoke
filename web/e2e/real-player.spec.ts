// Real-stack playback in Firefox and WebKit of the packages the Chromium
// pipeline run just published (e2e/.output/real/packages.json): real media and
// words.json through the API's signed redirect to MinIO (CORS), with the
// edited word timing driving the captions.
import { expect, test } from '@playwright/test'
import { readResults, real, watchErrors } from './support/realStack'

// Results are read when each test runs (after the Chromium project wrote
// them), not at collection time.
for (const fixture of ['ru-audio.wav', 'en-video.mp4']) {
  test(`real package ${fixture} plays with the edited caption timing`, async ({ page, browserName }) => {
    // Playwright's WebKit build for Windows loads media without the browser's
    // cookies, so the session-authenticated video route answers 401 there
    // (observed through a logging proxy; the same signed URL plays when given
    // directly). Safari sends cookies with same-origin media requests. Reported
    // as skipped, never as a pass.
    test.skip(browserName === 'webkit' && process.platform === 'win32',
      'Playwright WebKit on Windows sends media requests without cookies (401 on /v1/packages/{id}/files/video/final.mp4)')
    const r = readResults().find((x) => x.fixture === fixture)
    expect(r, `no published package recorded for ${fixture} (run the real-chromium project first)`).toBeDefined()
    if (!r) return
    // Sign in through the UI like staff do (the anonymous session probe on
    // /login answers 401 by design, so errors count from here on).
    await page.goto('/login')
    await page.getByLabel('Электронная почта').fill(real.email)
    await page.getByLabel('Пароль').fill(real.password)
    await page.getByRole('button', { name: 'Войти' }).click()
    await expect(page).toHaveURL(/\/productions$/)
    const errors = watchErrors(page)
    await page.goto(`/packages/${r.packageId}`)
    const video = page.locator('video')
    await expect(video).toHaveAttribute('src', `/v1/packages/${r.packageId}/files/video/final.mp4`)
    await expect.poll(() => video.evaluate((v: HTMLVideoElement) => v.readyState), { timeout: 60_000 }).toBeGreaterThanOrEqual(1)
    const duration = await video.evaluate((v: HTMLVideoElement) => v.duration)
    expect(Math.abs(duration * 1000 - r.durationMs)).toBeLessThanOrEqual(150)
    await page.getByRole('button', { name: 'Воспроизвести' }).click()
    await expect.poll(() => video.evaluate((v: HTMLVideoElement) => v.currentTime), { timeout: 30_000 }).toBeGreaterThan(0.3)
    if (r.word) {
      const w = r.word
      const active = page.locator('[data-word][data-state="active"]')
      const seek = (ms: number) =>
        video.evaluate((v: HTMLVideoElement, t: number) => {
          v.pause()
          v.currentTime = t
        }, ms / 1000)
      await seek((w.startMs + w.endMs) / 2)
      await expect(active).toHaveText(w.text)
      await seek((w.endMs + w.oldEndMs) / 2)
      await expect(active.filter({ hasText: w.text })).toHaveCount(0)
    }
    expect(errors).toEqual([])
  })
}
