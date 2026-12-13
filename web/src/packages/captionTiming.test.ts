import { describe, expect, it } from 'vitest'
import { COUNTDOWN_MIN_GAP_MS, countdownFor, wordProgress } from './KaraokePlayerCore'
import type { Line } from '../editor/types'

const line = (id: string, start: number, end: number, words: [number, number][] = [[start, end]]): Line => ({
  id, text: id, start_ms: start, end_ms: end, confidence: 1,
  words: words.map(([s, e], i) => ({ text: `${id}${i}`, start_ms: s, end_ms: e, confidence: 1 })),
})

describe('countdownFor', () => {
  // Intro of 8 s, a short 1 s breath, then a 6 s instrumental break.
  const lines = [line('a', 8000, 10000), line('b', 11000, 13000), line('c', 19000, 21000)]

  it('uses a 5 second threshold', () => {
    expect(COUNTDOWN_MIN_GAP_MS).toBe(5000)
  })

  it('counts the first line down from the start of the song', () => {
    expect(countdownFor(lines, 0)).toEqual({ line: 0, progress: 0 })
    expect(countdownFor(lines, 4000)).toEqual({ line: 0, progress: 0.5 })
    expect(countdownFor(lines, 7999)?.line).toBe(0)
  })

  it('disappears once singing starts and inside a line', () => {
    expect(countdownFor(lines, 8000)).toBeNull()
    expect(countdownFor(lines, 9000)).toBeNull()
  })

  it('skips gaps shorter than the threshold', () => {
    expect(countdownFor(lines, 10500)).toBeNull()
  })

  it('counts a long break down from the end of the previous line', () => {
    expect(countdownFor(lines, 13000)).toEqual({ line: 2, progress: 0 })
    expect(countdownFor(lines, 16000)).toEqual({ line: 2, progress: 0.5 })
  })

  it('applies the threshold inclusively', () => {
    const exact = [line('a', 0, 1000), line('b', 6000, 7000)]
    expect(countdownFor(exact, 3500)).toEqual({ line: 1, progress: 0.5 })
    const short = [line('a', 0, 1000), line('b', 5999, 7000)]
    expect(countdownFor(short, 3500)).toBeNull()
  })

  it('counts to the first sung word, not to a padded line start', () => {
    const padded = [line('a', 5000, 9000, [[6000, 9000]])]
    expect(countdownFor(padded, 3000)).toEqual({ line: 0, progress: 0.5 })
    expect(countdownFor(padded, 5500)?.line).toBe(0)
    expect(countdownFor(padded, 6000)).toBeNull()
  })

  it('falls back to the line start for a line without words', () => {
    const bare = [line('a', 6000, 8000, [])]
    expect(countdownFor(bare, 3000)).toEqual({ line: 0, progress: 0.5 })
  })

  it('is null after the last line and for no lines', () => {
    expect(countdownFor(lines, 22000)).toBeNull()
    expect(countdownFor([], 1000)).toBeNull()
  })
})

describe('wordProgress', () => {
  const word = { text: 'w', start_ms: 1000, end_ms: 2000, confidence: 1 }

  it('is the clamped fraction of the word sung', () => {
    expect(wordProgress(word, 500)).toBe(0)
    expect(wordProgress(word, 1250)).toBe(0.25)
    expect(wordProgress(word, 2500)).toBe(1)
  })

  it('is complete for a zero-length word', () => {
    expect(wordProgress({ ...word, end_ms: 1000 }, 1000)).toBe(1)
  })
})
