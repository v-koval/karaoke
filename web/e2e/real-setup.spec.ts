// Real-stack setup: the stack answers, the first admin can log in and the
// legal SoundFont (FluidR3_GM, MIT) is imported through the admin API.
import { expect, test } from '@playwright/test'
import { apiLogin, ensureSoundFont } from './support/realStack'

test('real stack is healthy and has the acceptance SoundFont', async ({ request }) => {
  test.setTimeout(10 * 60_000)
  expect((await request.get('/healthz')).status()).toBe(200)
  await apiLogin(request)
  const sf = await ensureSoundFont(request)
  expect(sf.sha256).toMatch(/^[0-9a-f]{64}$/)
})
