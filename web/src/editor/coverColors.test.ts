import { describe, expect, it } from 'vitest'
import { rotateHue } from './coverColors'

describe('rotateHue (mirrors the worker cover gradient)', () => {
  it.each([
    ['#ff0000', '#ffaa00'],
    ['#2b1055', '#551051'],
    ['#14141f', '#1b141f'],
    ['#808080', '#808080'],
    ['#f2c14e', '#b6f24e'],
    ['#0f2a3d', '#130f3d'],
    ['#FF0000', '#ffaa00'],
  ])('%s → %s', (color, expected) => {
    expect(rotateHue(color)).toBe(expected)
  })
})
