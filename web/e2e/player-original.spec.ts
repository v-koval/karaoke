import { expect, test, type Page } from '@playwright/test'
import { FakeParticipantApi, PARTICIPANT_PASSWORD, STAR, login, watchErrors } from './support/fakeParticipantApi'

// The original track on real media in every engine: a hidden <audio>
// (storage-server.mjs serves a PCM WAV fixture, media.ts) follows the <video>
// clock, and switching only flips `muted`. Headless browsers give no audio
// output to listen to, so "heard" is the state the player sets: the original
// plays unmuted, at the video's position, while the video is muted.
//
// The fixture video lasts five seconds, so every step stays short.

type MediaState = { paused: boolean; muted: boolean; time: number; volume: number }
const state = (page: Page, selector: string) =>
  page.locator(selector).evaluate((m: HTMLMediaElement): MediaState => ({ paused: m.paused, muted: m.muted, time: m.currentTime, volume: m.volume }))
const video = (page: Page) => state(page, 'video')
const original = (page: Page) => state(page, 'audio[data-testid="karaoke-original"]')
const FALLBACK = 'Оригинальный трек недоступен — играет минусовка.'
// The login page asks whether registration is open; this fake does not implement it.
const REGISTER_STATUS = { method: 'GET', path: '/v1/auth/register/status', status: 404 }

/** The original is what plays: unmuted and advancing on the video's clock, the backing track muted. */
async function expectOriginalHeard(page: Page) {
  await expect
    .poll(async () => {
      const [v, a] = [await video(page), await original(page)]
      return { videoPlaying: !v.paused, videoMuted: v.muted, audioPlaying: !a.paused, audioMuted: a.muted, audible: a.volume > 0 }
    }, { timeout: 10_000, message: 'the original plays unmuted and the video is muted' })
    .toEqual({ videoPlaying: true, videoMuted: true, audioPlaying: true, audioMuted: false, audible: true })
  const start = (await original(page)).time
  await expect.poll(async () => (await original(page)).time, { timeout: 3_000, message: 'the original advances' }).toBeGreaterThan(start + 0.2)
  await expect
    .poll(async () => Math.abs((await original(page)).time - (await video(page)).time), { timeout: 3_000, message: 'the original follows the video clock' })
    .toBeLessThan(0.5)
}

async function openPlayer(page: Page, api: FakeParticipantApi, email: string) {
  await page.setViewportSize({ width: 1280, height: 900 })
  api.seedParticipant(email, PARTICIPANT_PASSWORD)
  await login(page, email, PARTICIPANT_PASSWORD)
  await expect(page).toHaveURL(/\/catalog$/)
  // Navigate only once nothing is in flight (WebKit reports aborted fetches as page errors).
  await expect(page.getByRole('region', { name: 'Каталог' }).getByRole('listitem')).toHaveCount(24)
  await expect(page.getByText('История открытий пока пуста.')).toBeVisible()
  await expect(page.getByText('Добавьте песни в избранное.')).toBeVisible()
  await page.goto(`/catalog/${STAR}`)
}

async function playVideo(page: Page) {
  await expect.poll(async () => page.locator('video').evaluate((v: HTMLVideoElement) => v.readyState), { timeout: 15_000 }).toBeGreaterThanOrEqual(1)
  await page.getByRole('button', { name: 'Воспроизвести' }).click()
  await expect.poll(async () => (await video(page)).time, { timeout: 15_000, message: 'the video plays' }).toBeGreaterThan(0.2)
}

test.describe('participant player original track', () => {
  let api: FakeParticipantApi

  test.beforeEach(async ({ context }) => {
    api = new FakeParticipantApi()
    await api.install(context, 'participant')
  })

  test('switching to the original while playing keeps the video playing; a reload remembers it and Play makes it heard', async ({ page, browserName }) => {
    // Headless Firefox in the Linux container cannot open an audio output:
    // an audible <audio> fails there with MEDIA_ERR_DECODE ("Failed to
    // decode media"), even for PCM WAV, while the video plays (its AAC track
    // is not decoded at all). The fallback test below covers that path.
    test.skip(browserName === 'firefox', 'no audio output for <audio> in headless Firefox on Linux')
    api.publishOriginal(STAR)
    const errors = watchErrors(page, [REGISTER_STATUS])
    await openPlayer(page, api, 'original@example.test')

    const sound = page.getByRole('radiogroup', { name: 'Звук' })
    await expect(sound.getByRole('radio', { name: 'Минусовка' })).toBeChecked()
    await playVideo(page)
    expect(await video(page)).toMatchObject({ paused: false, muted: false })

    await sound.getByRole('radio', { name: 'Оригинал' }).click()
    // The switch neither pauses nor restarts the video.
    const atSwitch = (await video(page)).time
    expect((await video(page)).paused).toBe(false)
    await expectOriginalHeard(page)
    expect((await video(page)).time).toBeGreaterThan(atSwitch)
    await expect(page.getByRole('button', { name: 'Пауза' })).toBeVisible()

    // The choice is remembered by this browser; after a reload Play starts the original.
    await page.reload()
    await expect(page.getByRole('radiogroup', { name: 'Звук' }).getByRole('radio', { name: 'Оригинал' })).toBeChecked()
    await playVideo(page)
    await expectOriginalHeard(page)
    await expect(page.getByText('Не удалось включить оригинал', { exact: false })).toHaveCount(0)
    await expect(page.getByText(FALLBACK)).toHaveCount(0)

    expect(errors.unexpected()).toEqual([])
  })

  test('an original the browser cannot play falls back to the backing track without stopping the video', async ({ page }) => {
    api.publishOriginal(STAR, 'broken.wav')
    const errors = watchErrors(page, [REGISTER_STATUS])
    await openPlayer(page, api, 'broken-original@example.test')

    await playVideo(page)
    const sound = page.getByRole('radiogroup', { name: 'Звук' })
    // The broken file may already have been given up before the click.
    if (await sound.isVisible()) await sound.getByRole('radio', { name: 'Оригинал' }).click()
    await expect(page.getByText(FALLBACK)).toBeVisible()
    await expect(sound).toHaveCount(0)
    await expect(page.locator('audio')).toHaveCount(0)
    expect(await video(page)).toMatchObject({ paused: false, muted: false })
    // Bounded retries: the descriptor (with the original's URL) is fetched
    // at most once per automatic re-resolve.
    expect(api.playerDescriptors.filter((d) => d.production_id === STAR).length).toBeLessThanOrEqual(1 + 3)

    expect(errors.unexpected()).toEqual([])
  })
})
