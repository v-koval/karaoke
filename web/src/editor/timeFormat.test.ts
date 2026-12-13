import { describe, expect, it } from 'vitest'
import { formatTime, parseTime } from './timeFormat'

describe('formatTime', () => {
  it('formats milliseconds as m:ss.mmm', () => {
    expect(formatTime(0)).toBe('0:00.000')
    expect(formatTime(500)).toBe('0:00.500')
    expect(formatTime(73800)).toBe('1:13.800')
    expect(formatTime(3_725_004)).toBe('62:05.004')
  })
})

describe('parseTime', () => {
  it('accepts m:ss with optional fraction', () => {
    expect(parseTime('1:13.8')).toBe(73800)
    expect(parseTime('1:13')).toBe(73000)
    expect(parseTime('0:00.5')).toBe(500)
    expect(parseTime(' 2:05.004 ')).toBe(125004)
    expect(parseTime('1:13,8')).toBe(73800)
  })

  it('accepts plain integer milliseconds', () => {
    expect(parseTime('73800')).toBe(73800)
    expect(parseTime('0')).toBe(0)
  })

  it('rejects malformed input', () => {
    for (const bad of ['', '  ', '1:75', '1:5', 'abc', '-5', '1.5', '1:13.8888', '1::13']) expect(parseTime(bad)).toBeNull()
  })
})
