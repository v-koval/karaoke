import { expect, test } from 'vitest'
import { APP_NAME } from './scaffold'

test('scaffold constant', () => {
  expect(APP_NAME).toBe('Karaoke')
})
