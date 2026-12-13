// Real CPU acceptance through the UI (playwright.real.config.ts, Chromium):
// admin login, upload, the real worker pipeline to needs_editing, editor
// edits, explicit synth/no-vocals previews, reviewed publication, exact v1/v2
// package verification and playback with edited caption timing. Synth retains
// its note, GM program and original-with-vocals checks; separated mode never
// selects a SoundFont. Run: npm run test:e2e:real (see docs/operations.md).
import { join } from 'node:path'
import { expect, test, type Locator, type Page } from '@playwright/test'
import { accompanimentLabels, type AccompanimentMode } from '../src/accompaniment'
import type { Package } from '../src/api/packages'
import { OUTPUT, real, saveResult, SOUNDFONT_NAME, staffApi, verifyPackage, watchErrors, type PublishedResult } from './support/realStack'
import { formatTime, parseTime } from '../src/editor/timeFormat'

const FIXTURES: { file: string; language: 'ru' | 'en'; picture: 'visualizer' | 'source' }[] = [
  { file: 'ru-audio.wav', language: 'ru', picture: 'visualizer' },
  { file: 'en-video.mp4', language: 'en', picture: 'source' },
]
const MODES: AccompanimentMode[] = ['synth', 'demucs_no_vocals']

test.describe.configure({ mode: 'serial' })

async function login(page: Page) {
  await page.goto('/login')
  await page.getByLabel('Электронная почта').fill(real.email)
  await page.getByLabel('Пароль').fill(real.password)
  await page.getByRole('button', { name: 'Войти' }).click()
  await expect(page).toHaveURL(/\/productions$/)
}

/** Waits for the real pipeline, failing at once on a failed or cancelled production. */
async function waitForEditing(page: Page) {
  const status = page.locator('.job-status')
  const deadline = Date.now() + real.pipelineTimeoutMs
  let last = ''
  for (;;) {
    const text = ((await status.textContent()) ?? '').trim()
    if (text !== last) {
      console.log(`  ${new Date().toISOString().slice(11, 19)} ${text}`)
      last = text
    }
    if (text === 'Требуется редактирование') return
    if (text === 'Ошибка обработки' || text === 'Отменено') {
      throw new Error(`pipeline ${text}: ${await page.locator('.job-progress').innerText()}`)
    }
    if (Date.now() > deadline) throw new Error(`pipeline still "${text}" after ${real.pipelineTimeoutMs} ms`)
    await page.waitForTimeout(3000)
  }
}

async function chooseSoundFont(select: Locator) {
  const option = select.locator('option', { hasText: SOUNDFONT_NAME }).first()
  await expect(option).toBeAttached()
  await select.selectOption((await option.getAttribute('value'))!)
}

async function waitSaved(page: Page) {
  await expect(page.getByRole('status', { name: 'Состояние сохранения' })).toHaveText('Сохранено', { timeout: 30_000 })
}

for (const fx of FIXTURES) {
  for (const mode of MODES) {
    test(`real pipeline: ${fx.file} ${mode} from upload to a published and playing package`, async ({ page }) => {
      test.setTimeout(real.pipelineTimeoutMs + 25 * 60_000)
      await page.setViewportSize({ width: 1366, height: 900 })
      // The anonymous session probe on /login answers 401 by design; errors
      // count from the signed-in session on.
      await login(page)
      const errors = watchErrors(page)

      // Upload through the UI (presigned PUT straight to MinIO).
      const title = `Real ${fx.file} ${mode} ${Date.now().toString(36)}`
      await page.goto('/productions/new')
      await page.getByLabel('Название').fill(title)
      await page.getByLabel('Исполнитель').fill('Karaoke acceptance')
      await page.getByLabel('Язык').selectOption(fx.language)
      await page.getByLabel('Файл исходника').setInputFiles(join(real.fixtures, fx.file))
      await page.getByRole('button', { name: 'Загрузить' }).click()
      await expect(page).toHaveURL(/\/productions\/[0-9a-f-]{36}$/, { timeout: 120_000 })
      const productionId = page.url().split('/').at(-1)!

      await waitForEditing(page)
      // The operator sees every stage with its time, attempts and warnings.
      const stages = page.getByRole('table', { name: 'Этапы обработки' })
      await expect(stages.locator('tbody tr')).toHaveCount(4)
      const stageRows = await stages.locator('tbody tr').evaluateAll((rows) =>
        rows.map((r) => Array.from(r.querySelectorAll('td')).map((td) => td.textContent ?? '')),
      )
      for (const row of stageRows) expect(row[1]).toBe('Готово')
      console.log(`  stages ${fx.file} ${mode}: ${JSON.stringify(stageRows)}`)

      await page.getByRole('link', { name: 'Открыть редактор' }).click()
      await expect(page.getByRole('heading', { name: `Редактор: ${title}` })).toBeVisible()
      await waitSaved(page)

      if (mode === 'synth') {
        // Existing synth edit evidence: add a note and change its GM program.
        // Basic Pitch has an "Other" track; MR-MT3 may use instrument names,
        // so select an unmuted pitched track rather than skipping the UI run.
        const other = page.getByRole('button', { name: 'Other', exact: true })
        if ((await other.count()) > 0) await other.click()
        else {
          const audiblePitched = page.locator('.track-list li')
            .filter({ hasNot: page.locator('.track-kind', { hasText: 'ударные' }) })
            .filter({ hasNot: page.locator('input[aria-label^="Без звука:"]:checked') })
          await expect(audiblePitched.first()).toBeVisible()
          await audiblePitched.first().locator('button.track-select').click()
        }
        await page.getByRole('button', { name: 'Добавить ноту' }).click()
        const pitch = page.getByLabel('Высота (0–127)')
        await pitch.fill('74')
        await pitch.press('Enter')
        const program = page.getByLabel('Инструмент (GM)')
        await program.selectOption((await program.inputValue()) === '40' ? '39' : '40')
      }
      // Both formats keep the real edited word-boundary/caption assertion.
      let word: PublishedResult['word'] = null
      const line1 = page.getByRole('listitem', { name: 'Строка 1', exact: true })
      if ((await line1.count()) > 0) {
        await line1.getByRole('button', { name: 'Слова строки 1' }).click()
        const start = parseTime(await line1.getByLabel('Начало слова 1', { exact: true }).inputValue())!
        const endField = line1.getByLabel('Конец слова 1', { exact: true })
        const oldEnd = parseTime(await endField.inputValue())!
        const end = start + Math.floor((oldEnd - start) / 2)
        expect(end).toBeGreaterThan(start)
        await endField.fill(formatTime(end))
        await endField.press('Enter')
        word = { text: await line1.getByLabel('Слово 1', { exact: true }).inputValue(), startMs: start, endMs: end, oldEndMs: oldEnd }
      } else {
        // Empty recognition stays empty (nothing fabricated) and is explained.
        await expect(page.getByText('В тексте нет строк.')).toBeVisible()
      }
      await waitSaved(page)

      const preview = page.locator('.preview-panel')
      // A fresh browser context always starts in synth mode, then the test
      // explicitly selects the mode it is accepting.
      await expect(preview.getByRole('radio', { name: accompanimentLabels.synth, exact: true })).toBeChecked()
      await preview.getByRole('radio', { name: accompanimentLabels[mode], exact: true }).check()
      if (mode === 'synth') await chooseSoundFont(preview.getByLabel('SoundFont'))
      else await expect(preview.getByLabel('SoundFont')).toHaveCount(0)
      await expect(preview.getByRole('radio', { name: accompanimentLabels[mode], exact: true })).toBeChecked()
      await preview.getByLabel('Начало фрагмента, с').fill('0')
      await preview.getByLabel('Конец фрагмента, с').fill('5') // both fixtures are longer than 5 s
      await preview.getByRole('button', { name: 'Отрендерить фрагмент' }).click()
      await expect(preview.getByRole('status')).toContainText('Готов фрагмент', { timeout: 10 * 60_000 })
      const audio = preview.locator('audio')
      await expect.poll(() => audio.evaluate((a: HTMLAudioElement) => a.readyState), { timeout: 30_000 }).toBeGreaterThanOrEqual(1)
      await audio.evaluate((a: HTMLAudioElement) => a.play())
      await expect.poll(() => audio.evaluate((a: HTMLAudioElement) => a.currentTime), { timeout: 30_000 }).toBeGreaterThan(0.2)
      if (mode === 'synth') {
        await preview.getByRole('radio', { name: 'Оригинал с вокалом', exact: true }).check()
        // A boolean, so a failure never prints the signed source URL.
        await expect.poll(async () => new URL(await audio.evaluate((a: HTMLAudioElement) => a.currentSrc || 'about:blank')).pathname.includes('/sources/'),
          { timeout: 30_000, message: 'the original-with-vocals preview plays the source' }).toBe(true)
      }
      await audio.evaluate((a: HTMLAudioElement) => a.pause())

      // Reviewed publication in the same explicitly selected mode.
      await page.getByRole('button', { name: 'Опубликовать…' }).click()
      const dialog = page.getByRole('dialog', { name: 'Публикация пакета' })
      await dialog.getByRole('radio', { name: accompanimentLabels[mode], exact: true }).check()
      if (mode === 'synth') await chooseSoundFont(dialog.getByLabel('SoundFont'))
      else await expect(dialog.getByLabel('SoundFont')).toHaveCount(0)
      await dialog.getByRole('checkbox', { name: /Я прослушал/ }).check()
      await dialog.getByRole('button', { name: 'Отрендерить и опубликовать' }).click()
      const open = dialog.getByRole('link', { name: 'Открыть опубликованный пакет' })
      await expect(open).toBeVisible({ timeout: 15 * 60_000 })
      await open.click()
      await expect(page).toHaveURL(/\/packages\/[0-9a-f-]{36}$/)
      const packageId = page.url().split('/').at(-1)!

      const manifest = await verifyPackage(page.request, packageId, join(OUTPUT, packageId), {
        formatVersion: mode === 'synth' ? 1 : 2,
        mode,
        picture: fx.picture,
      })
      await expect(page.locator('.package-meta')).toContainText(`Фонограмма ${accompanimentLabels[mode]}`)

      // Player: real media through the signed redirect, captions from words.json.
      await expect(page.getByRole('heading', { name: title })).toBeVisible()
      const video = page.locator('video')
      await expect.poll(() => video.evaluate((v: HTMLVideoElement) => v.readyState), { timeout: 60_000 }).toBeGreaterThanOrEqual(1)
      const dims = await video.evaluate((v: HTMLVideoElement) => [v.videoWidth, v.videoHeight])
      expect(dims).toEqual(fx.picture === 'source' ? [640, 360] : [1280, 720])
      await page.getByRole('button', { name: 'Воспроизвести' }).click()
      await expect.poll(() => video.evaluate((v: HTMLVideoElement) => v.currentTime), { timeout: 30_000 }).toBeGreaterThan(0.3)
      if (word) {
        const active = page.locator('[data-word][data-state="active"]')
        const seek = (ms: number) =>
          video.evaluate((v: HTMLVideoElement, t: number) => {
            v.pause()
            v.currentTime = t
          }, ms / 1000)
        await seek((word.startMs + word.endMs) / 2)
        await expect(active).toHaveText(word.text)
        await seek((word.endMs + word.oldEndMs) / 2)
        await expect(active.filter({ hasText: word.text })).toHaveCount(0)
      }

      // The staff package names the revision and SoundFont later republication reuses.
      const pkg = await staffApi<Package>(page.request, 'GET', `/v1/packages/${packageId}`)
      expect(pkg.production_id).toBe(productionId)
      expect(pkg.revision_id).toBe(manifest.revision_id)
      const soundfontId = pkg.accompaniment_mode === 'synth' ? pkg.soundfont_id : null
      saveResult({
        fixture: fx.file, mode, language: fx.language, productionId, packageId, revisionId: pkg.revision_id, soundfontId,
        durationMs: manifest.duration_ms, word, stages: stageRows,
      })
      expect(errors).toEqual([])
    })
  }
}
