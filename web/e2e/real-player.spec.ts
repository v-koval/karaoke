// Real-stack playback in Firefox and WebKit of every v1/v2 package the
// Chromium pipeline just published (e2e/.output/real/packages.json): real
// media and words.json through signed MinIO redirects, mode metadata, duration,
// playback and edited caption timing.
import { expect, test } from '@playwright/test'
import { accompanimentLabels, type AccompanimentMode } from '../src/accompaniment'
import { readResults, real, watchErrors } from './support/realStack'

const MODES: AccompanimentMode[] = ['synth', 'demucs_no_vocals']

// Results are read when each test runs (after the Chromium project wrote
// them), not at collection time.
for (const fixture of ['ru-audio.wav', 'en-video.mp4']) {
  for (const mode of MODES) {
    test(`real ${mode} package ${fixture} plays with the edited caption timing`, async ({ page }) => {
      const r = readResults().find((x) => x.fixture === fixture && x.mode === mode)
      expect(r, `no ${mode} package recorded for ${fixture} (run the real-chromium project first)`).toBeDefined()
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
      await expect(page.locator('.package-meta')).toContainText(`Фонограмма ${accompanimentLabels[mode]}`)
      const video = page.locator('video')
      // The media element gets only the short-lived signed storage URL resolved
      // through the authenticated JSON route, never the cookie-protected API path.
      // Compared as booleans so a failure never prints the signed URL.
      await expect.poll(async () => /X-Amz-Signature=/.test((await video.getAttribute('src')) ?? ''),
        { message: 'the video src is a signed storage URL' }).toBe(true)
      expect(((await video.getAttribute('src')) ?? '').includes('/v1/'), 'the video src is not an API path').toBe(false)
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
}
