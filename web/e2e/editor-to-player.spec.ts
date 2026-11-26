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
  const wordStart = line1.getByLabel('Начало слова 2, мс')
  await wordStart.fill('1100')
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
  await expect(dialog.getByLabel('SoundFont')).toBeFocused()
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

  expect(api.renderBodies).toEqual([{ soundfont_id: SOUNDFONT, reviewed: true, allow_empty_score: false }])
  const saved = api.children.at(-1)!.body as { score: { tracks: { notes: unknown[] }[] }; lyrics: { lines: { words: { start_ms: number }[] }[] } }
  expect(saved.score.tracks[0].notes).toHaveLength(3)
  expect(saved.lyrics.lines[0].words[1].start_ms).toBe(1100)

  await open.click()
  await expect(page).toHaveURL(new RegExp(`/packages/${PACKAGE}$`))
  await expect(page.getByRole('heading', { name: 'Тестовая песня' })).toBeVisible()
  const video = page.locator('video')
  await expect(video).toHaveCount(1)
  // Only the signed storage URL reaches the media element (no cookie needed).
  await expect(video).toHaveAttribute('src', SIGNED_VIDEO_URL)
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
