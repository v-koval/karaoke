import { expect, test, type Page } from '@playwright/test'
import { FakeApi, PACKAGE, PRODUCTION, SIGNED_VIDEO_URL, SOUNDFONT } from './support/fakeApi'

function watchErrors(page: Page) {
  const errors: string[] = []
  page.on('pageerror', (err) => errors.push(`pageerror: ${err.message}`))
  page.on('console', (msg) => {
    if (msg.type() === 'error') errors.push(`console: ${msg.text()}`)
  })
  return errors
}

const activeWord = (page: Page) => page.locator('[data-word][data-state="active"]')
const videoTime = (page: Page) => page.locator('video').evaluate((v: HTMLVideoElement) => v.currentTime)

test('edit a note and a cue, review and publish, then play the package in sync', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 })
  const api = new FakeApi()
  await api.install(page)
  const errors = watchErrors(page)

  await page.goto(`/productions/${PRODUCTION}/editor`)
  await expect(page.getByRole('heading', { name: /Редактор: Тестовая песня/ })).toBeVisible()

  // One note edit: add a note in the piano roll's active track.
  await page.getByRole('button', { name: 'Добавить ноту' }).click()
  // One cue edit: the second word of line 1 now starts at 1.1 s instead of 1.5 s.
  const line1 = page.getByRole('listitem', { name: 'Строка 1', exact: true })
  await line1.getByRole('button', { name: 'Слова строки 1' }).click()
  const wordStart = line1.getByLabel('Начало слова 2', { exact: true })
  await wordStart.fill('0:01.100')
  await wordStart.press('Enter')

  // Publish: explicit review, a SoundFont, pending edits saved first.
  const trigger = page.getByRole('button', { name: 'Опубликовать…' })
  await trigger.click()
  const dialog = page.getByRole('dialog', { name: 'Публикация пакета' })
  // Keyboard: focus starts on the dialog, Tab/Shift+Tab stay inside, Escape returns to the trigger.
  await expect(dialog).toBeFocused()
  await page.keyboard.press('Shift+Tab')
  await expect(dialog.getByRole('button', { name: 'Закрыть' })).toBeFocused()
  await page.keyboard.press('Tab')
  await expect(dialog.getByRole('radio', { name: 'Синтез', exact: true })).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(dialog).toHaveCount(0)
  await expect(trigger).toBeFocused()
  await trigger.click()
  const publish = dialog.getByRole('button', { name: 'Отрендерить и опубликовать' })
  await expect(publish).toBeDisabled()
  await dialog.getByLabel('SoundFont').selectOption(SOUNDFONT)
  await dialog.getByRole('checkbox', { name: /Я прослушал/ }).check()
  await publish.click()
  await expect(dialog.getByRole('progressbar', { name: 'Рендер пакета' })).toBeVisible()
  const open = dialog.getByRole('link', { name: 'Открыть опубликованный пакет' })
  await expect(open).toBeVisible()

  expect(api.renderBodies).toEqual([{ accompaniment_mode: 'synth', soundfont_id: SOUNDFONT, reviewed: true, allow_empty_score: false }])
  const saved = api.children.at(-1)!.body as { score: { tracks: { notes: unknown[] }[] }; lyrics: { lines: { words: { start_ms: number }[] }[] } }
  expect(saved.score.tracks[0].notes).toHaveLength(3)
  expect(saved.lyrics.lines[0].words[1].start_ms).toBe(1100)

  await open.click()
  await expect(page).toHaveURL(new RegExp(`/packages/${PACKAGE}$`))
  await expect(page.getByRole('heading', { name: 'Тестовая песня' })).toBeVisible()
  await expect(page.getByText(/Фонограмма Синтез/)).toBeVisible()
  await expect(page.getByText(/SoundFont 2\.0/)).toBeAttached()
  const video = page.locator('video')
  await expect(video).toHaveCount(1)
  // Only the signed storage URL reaches the media element (no cookie needed).
  await expect(video).toHaveAttribute('src', /^http:\/\/127\.0\.0\.1:\d+\/storage\/final\.mp4\?X-Amz-Signature=e2e&exp=\d+&n=1&t=\w+$/)
  await expect(page.getByRole('region', { name: 'Субтитры' })).toContainText('Раз')

  // Playback advances the media clock and the highlight follows it.
  await page.getByRole('button', { name: 'Воспроизвести' }).click()
  await expect.poll(() => videoTime(page), { message: 'video.currentTime advances' }).toBeGreaterThan(0.3)
  await expect(activeWord(page)).toHaveText('Раз')

  // Seeking while paused keeps the captions in sync.
  await video.evaluate((v: HTMLVideoElement) => {
    v.pause()
    v.currentTime = 1.2
  })
  await expect(activeWord(page)).toHaveText('два') // only true with the edited cue (1.1 s)

  // Resume, then seek during playback: no pause is involved.
  await video.evaluate((v: HTMLVideoElement) => {
    const w = window as unknown as { pauseEvents: number }
    w.pauseEvents = 0
    v.addEventListener('pause', () => w.pauseEvents++)
  })
  await page.getByRole('button', { name: 'Воспроизвести' }).click()
  await expect.poll(() => videoTime(page), { message: 'playback resumes from 1.2 s' }).toBeGreaterThan(1.35)
  await expect(activeWord(page)).toHaveText('два')
  const pausedAtSeek = await video.evaluate((v: HTMLVideoElement) => {
    const paused = v.paused
    v.currentTime = 3.95
    return paused
  })
  expect(pausedAtSeek).toBe(false)
  await expect(activeWord(page)).toHaveText('четыре')
  expect(await video.evaluate((v: HTMLVideoElement) => v.paused)).toBe(false)
  expect(await page.evaluate(() => (window as unknown as { pauseEvents: number }).pauseEvents)).toBe(0)
  await expect.poll(() => videoTime(page)).toBeGreaterThan(4.0)

  // Hiding the page pauses playback.
  await page.evaluate(() => {
    Object.defineProperty(document, 'hidden', { configurable: true, get: () => true })
    document.dispatchEvent(new Event('visibilitychange'))
  })
  await expect.poll(() => video.evaluate((v: HTMLVideoElement) => v.paused)).toBe(true)

  expect(api.requests.filter((u) => u.includes('/source-url'))).toEqual([])
  expect(api.unexpected).toEqual([])
  expect(errors).toEqual([])
})

test('preview and publish a separated accompaniment, then play its v2 package without SoundFont or switching', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 })
  const api = new FakeApi()
  await api.install(page)
  const errors = watchErrors(page)

  await page.goto(`/productions/${PRODUCTION}/editor`)
  await expect(page.getByRole('heading', { name: /Редактор: Тестовая песня/ })).toBeVisible()
  await page.getByRole('radio', { name: 'Оригинал без вокала', exact: true }).check()
  await page.getByRole('button', { name: 'Отрендерить фрагмент' }).click()
  await expect(page.locator('.preview-status')).toContainText('Готов фрагмент 0–5 с.')
  await expect(page.locator('audio')).toHaveAttribute('src', /\/storage\/final\.mp4\?.*n=0/)
  expect(api.previewBodies).toEqual([{ start_ms: 0, end_ms: 5000, accompaniment_mode: 'demucs_no_vocals' }])
  expect(api.previewBodies[0]).not.toHaveProperty('soundfont_id')

  await page.getByRole('button', { name: 'Опубликовать…' }).click()
  const dialog = page.getByRole('dialog', { name: 'Публикация пакета' })
  await expect(dialog.getByRole('radio', { name: 'Оригинал без вокала', exact: true })).toBeChecked()
  await expect(dialog.getByLabel('SoundFont')).toHaveCount(0)
  await dialog.getByRole('checkbox', { name: /Я прослушал/ }).check()
  await dialog.getByRole('button', { name: 'Отрендерить и опубликовать' }).click()
  const open = dialog.getByRole('link', { name: 'Открыть опубликованный пакет' })
  await expect(open).toBeVisible()
  expect(api.renderBodies).toEqual([{ accompaniment_mode: 'demucs_no_vocals', reviewed: true, allow_empty_score: false }])
  expect(api.renderBodies[0]).not.toHaveProperty('soundfont_id')

  await open.click()
  await expect(page).toHaveURL(new RegExp(`/packages/${PACKAGE}$`))
  await expect(page.getByText(/Фонограмма Оригинал без вокала/)).toBeVisible()
  await expect(page.getByText(/SoundFont/)).toHaveCount(0)
  await expect(page.getByRole('radio')).toHaveCount(0)
  await expect(page.getByRole('group', { name: 'Источник звука' })).toHaveCount(0)
  await expect(page.locator('video, audio')).toHaveCount(1)
  const video = page.locator('video')
  await expect(video).toHaveAttribute('src', /^http:\/\/127\.0\.0\.1:\d+\/storage\/final\.mp4\?X-Amz-Signature=e2e&exp=\d+&n=1&t=\w+$/)
  await expect(page.getByRole('region', { name: 'Субтитры' })).toContainText('Раз')
  await page.getByRole('button', { name: 'Воспроизвести' }).click()
  await expect.poll(() => videoTime(page), { message: 'v2 final.mp4 plays' }).toBeGreaterThan(0.3)

  const videoUrlRequests = api.requests.filter((u) => new URL(u).pathname === `/v1/packages/${PACKAGE}/file-url/video/final.mp4`)
  expect(videoUrlRequests).toHaveLength(1)
  expect(api.requests.filter((u) => u.includes('/source-url'))).toEqual([])
  expect(api.unexpected).toEqual([])
  expect(errors).toEqual([])
})

test('an expiring signed video URL is re-resolved in time, keeping position and play/pause state', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 })
  const api = new FakeApi()
  api.signedTtlMs = 8_000 // the storage stand-in answers 403 after this
  await api.install(page)
  const errors = watchErrors(page)
  await api.publishInitial()
  await page.goto(`/packages/${PACKAGE}`)
  const video = page.locator('video')
  await expect.poll(() => video.evaluate((v: HTMLVideoElement) => v.readyState)).toBeGreaterThanOrEqual(1)
  const src = () => video.evaluate((v: HTMLVideoElement) => v.currentSrc || v.src)

  // Playing through a refresh (half speed, so the five-second fixture lasts
  // past the first refresh at about five seconds).
  await video.evaluate((v: HTMLVideoElement) => {
    v.defaultPlaybackRate = 0.5
    v.playbackRate = 0.5
  })
  await page.getByRole('button', { name: 'Воспроизвести' }).click()
  const first = await src()
  await expect.poll(src, { timeout: 15_000, message: 'refreshed before expiry' }).not.toBe(first)
  await expect.poll(() => video.evaluate((v: HTMLVideoElement) => !v.paused && v.readyState >= 2), { timeout: 10_000 }).toBe(true)
  const t1 = await video.evaluate((v: HTMLVideoElement) => v.currentTime)
  await expect.poll(() => video.evaluate((v: HTMLVideoElement) => v.currentTime), { message: 'still playing' }).not.toBe(t1)

  // Paused through the next refresh: the video is not reloaded, it stays
  // paused at the same position, and resuming continues on the new URL.
  await page.getByRole('button', { name: 'Пауза' }).click()
  await expect.poll(() => video.evaluate((v: HTMLVideoElement) => v.paused)).toBe(true)
  const pausedAt = await video.evaluate((v: HTMLVideoElement) => v.currentTime)
  const pausedSrc = await src()
  const issued = api.signedUrls.length
  await expect.poll(() => api.signedUrls.length, { timeout: 15_000, message: 'refreshed while paused' }).toBeGreaterThan(issued)
  expect(await src()).toBe(pausedSrc)
  expect(await video.evaluate((v: HTMLVideoElement) => v.paused)).toBe(true)
  expect(await video.evaluate((v: HTMLVideoElement) => v.currentTime)).toBeCloseTo(pausedAt, 1)
  // Let the URL the paused element still holds expire (the storage stand-in then answers 403).
  const heldExpiry = Number(new URL(pausedSrc).searchParams.get('exp'))
  await page.waitForTimeout(Math.max(0, heldExpiry - Date.now()) + 500)
  await page.getByRole('button', { name: 'Воспроизвести' }).click()
  await expect.poll(src, { timeout: 10_000 }).toBe(api.signedUrls[api.signedUrls.length - 1])
  await expect.poll(() => video.evaluate((v: HTMLVideoElement, from: number) => !v.paused && v.currentTime > from + 0.3, pausedAt), {
    timeout: 10_000, message: 'playback continues from the paused position on the new URL',
  }).toBe(true)
  await expect(page.getByRole('alert')).toHaveCount(0)
  expect(api.signedUrls.length).toBeGreaterThanOrEqual(3)
  expect(errors).toEqual([])
})

test('Play pressed before the signed video URL arrives starts playback once it is ready', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 })
  const api = new FakeApi()
  api.fileUrlDelayMs = 2_000
  await api.install(page)
  const errors = watchErrors(page)
  await api.publishInitial()
  await page.goto(`/packages/${PACKAGE}`)
  const video = page.locator('video')
  await page.getByRole('button', { name: 'Воспроизвести' }).click()
  expect(await video.getAttribute('src')).toBeNull() // still waiting for the URL
  await expect(page.getByRole('button', { name: 'Пауза' })).toBeVisible()
  await expect.poll(() => video.evaluate((v: HTMLVideoElement) => !v.paused && v.currentTime > 0.3), {
    timeout: 15_000, message: 'playback starts by the earlier intent',
  }).toBe(true)
  expect(errors).toEqual([])
})

test('a signed URL refused (403) during active playback is recovered on a fresh URL and playback continues', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 })
  const api = new FakeApi() // ten-minute URLs: no proactive refresh happens in this test
  await api.install(page)
  const errors = watchErrors(page)
  await api.publishInitial()
  // Serve the video in small, slow ranges so the browser keeps requesting while playing.
  const control = (query: string) => fetch(`${new URL(SIGNED_VIDEO_URL).origin}/control?t=${api.storageToken}&${query}`, { method: 'POST' })
  await control('chunk=8192&delay=300')
  await page.goto(`/packages/${PACKAGE}`)
  const video = page.locator('video')
  await expect.poll(() => video.evaluate((v: HTMLVideoElement) => v.readyState)).toBeGreaterThanOrEqual(1)
  const src = () => video.evaluate((v: HTMLVideoElement) => v.currentSrc || v.src)
  const first = await src()
  await page.getByRole('button', { name: 'Воспроизвести' }).click()
  await expect.poll(() => video.evaluate((v: HTMLVideoElement) => !v.paused && v.currentTime > 0.3), { timeout: 15_000 }).toBe(true)
  const unbuffered = await video.evaluate((v: HTMLVideoElement) => v.buffered.length === 0 || v.buffered.end(v.buffered.length - 1) < v.duration * 0.6)
  expect(unbuffered, 'the browser still has to request much more of the video').toBe(true)
  // The storage stand-in now refuses every URL issued so far (n <= 1): the next range request gets 403.
  const playingAt = await video.evaluate((v: HTMLVideoElement) => v.currentTime)
  // Keep the slow small ranges: several more requests are needed, so one of
  // them is certain to hit the revocation during playback.
  await control('revoked=1')
  await expect.poll(() => api.signedUrls.length, { timeout: 20_000, message: 'a fresh signed URL was resolved' }).toBe(2)
  await expect.poll(src, { timeout: 10_000 }).toBe(api.signedUrls[1])
  expect(api.signedUrls[1]).not.toBe(first)
  await expect.poll(() => video.evaluate((v: HTMLVideoElement, from: number) => !v.paused && v.currentTime > from + 0.5, playingAt), {
    timeout: 15_000, message: 'playback continues on the fresh URL without user action',
  }).toBe(true)
  await expect(page.getByRole('button', { name: 'Пауза' })).toBeVisible()
  await expect(page.getByRole('alert')).toHaveCount(0)
  expect(errors.filter((e) => !e.includes('403'))).toEqual([])
})

for (const width of [360, 768, 1440]) {
  test(`package page fits a ${width}px viewport without horizontal overflow`, async ({ page }) => {
    await page.setViewportSize({ width, height: 800 })
    const api = new FakeApi()
    await api.install(page)
    const errors = watchErrors(page)
    await api.publishInitial()
    await page.goto(`/packages/${PACKAGE}`)
    const video = page.locator('video')
    await expect.poll(() => video.evaluate((v: HTMLVideoElement) => v.readyState)).toBeGreaterThanOrEqual(1)
    await expect(page.getByRole('region', { name: 'Субтитры' })).toBeVisible()
    await page.getByLabel('Размер субтитров').selectOption('xlarge')
    await page.getByRole('checkbox', { name: 'Высокий контраст' }).check()
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)
    expect(overflow).toBeLessThanOrEqual(0)
    const box = await video.boundingBox()
    expect(box).not.toBeNull()
    // 320x180 source: the element keeps 16:9.
    expect(box!.width / box!.height).toBeCloseTo(16 / 9, 1)
    expect(box!.x).toBeGreaterThanOrEqual(0)
    expect(box!.x + box!.width).toBeLessThanOrEqual(width)
    const captions = await page.getByRole('region', { name: 'Субтитры' }).boundingBox()
    expect(captions!.x + captions!.width).toBeLessThanOrEqual(width)
    expect(api.requests.filter((u) => u.includes('/source-url'))).toEqual([])
    expect(errors).toEqual([])
  })
}
