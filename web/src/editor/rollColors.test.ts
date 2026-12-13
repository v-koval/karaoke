import { describe, expect, it } from 'vitest'
import { FALLBACK_COLORS, readRollColors } from './rollColors'

describe('readRollColors', () => {
  it('takes colours from --roll-* variables and falls back for missing ones', () => {
    const el = document.createElement('div')
    el.style.setProperty('--roll-note', '#123456')
    document.body.append(el)
    const colors = readRollColors(el)
    expect(colors.note).toBe('#123456')
    expect(colors.white).toBe(FALLBACK_COLORS.white)
    el.remove()
  })
})
