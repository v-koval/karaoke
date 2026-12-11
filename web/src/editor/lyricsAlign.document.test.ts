import { describe, expect, it } from 'vitest'
import { alignReference, LOW_MATCH_RATIO, MAX_ALIGN_WORDS, type AlignmentResult } from './lyricsAlign'
import { validateLyrics } from './lyricsReducer'
import type { Lyrics } from './types'

const A = '219f3c3b-99b0-4970-a1ed-315f1630bb6b'
const B = '7c1d2e3f-4a5b-4c6d-8e7f-9a0b1c2d3e4f'
const NEW = '5e0c4b7a-1d2f-4e3a-9b8c-7d6e5f4a3b2c'

function base(): Lyrics {
  return {
    schema_version: 1, duration_ms: 10000, language: 'ru',
    lines: [
      {
        id: A, text: 'Раз два три', start_ms: 1000, end_ms: 3900, confidence: 0.9,
        words: [
          { text: 'Раз', start_ms: 1000, end_ms: 1800, confidence: 0.9 },
          { text: 'два', start_ms: 2000, end_ms: 2600, confidence: 0.4 },
          { text: 'три', start_ms: 3000, end_ms: 3900, confidence: 0.95 },
        ],
      },
      {
        id: B, text: 'четыре пять', start_ms: 5000, end_ms: 7000, confidence: 0.3,
        words: [
          { text: 'четыре', start_ms: 5000, end_ms: 5900, confidence: 0.8 },
          { text: 'пять', start_ms: 6000, end_ms: 7000, confidence: 0.7 },
        ],
      },
    ],
  }
}

function ok(r: AlignmentResult) {
  if (!r.ok) throw new Error(r.error)
  expect(validateLyrics(r.lyrics)).toEqual([])
  return r
}

const align = (ref: string, lyrics = base()) => ok(alignReference(lyrics, ref, () => NEW))
const words = (r: ReturnType<typeof ok>, li: number) => r.lyrics.lines[li].words.map((w) => [w.text, w.start_ms, w.end_ms, w.confidence])

describe('alignReference', () => {
  it('leaves the document unchanged for an identical text', () => {
    const r = align('Раз два три\nчетыре пять')
    expect(r.lyrics).toEqual(base())
    expect(r.stats).toEqual({ kept: 5, replaced: 0, inserted: 0, removed: 0, unplaced: 0 })
    expect(r.matchRatio).toBe(1)
  })

  it('replaces a misheard word and keeps its timing', () => {
    const r = align('Раз лист три\nчетыре пять')
    expect(words(r, 0)[1]).toEqual(['лист', 2000, 2600, 1])
    expect(r.lyrics.lines[0].text).toBe('Раз лист три')
    expect(r.stats.replaced).toBe(1)
    expect(r.lines[0].words[1]).toEqual({ kind: 'replaced', text: 'лист', old: 'два' })
  })

  it('places an inserted word into the gap between its neighbours', () => {
    const r = align('Раз и два три\nчетыре пять')
    expect(words(r, 0)[1]).toEqual(['и', 1800, 2000, 0.4])
    expect(r.lyrics.lines[0].confidence).toBe(0.4)
    expect(r.lines[0].words[1]).toEqual({ kind: 'inserted', text: 'и' })
  })

  it('places a word added at the end of a line right after it (at most 600 ms)', () => {
    const r = align('Раз два три эй\nчетыре пять')
    expect(words(r, 0)[3]).toEqual(['эй', 3900, 4500, 0.4])
    expect(r.lyrics.lines[0].end_ms).toBe(4500)
  })

  it('places a word added at the start of a line right before it', () => {
    const r = align('эй Раз два три\nчетыре пять')
    expect(words(r, 0)[0]).toEqual(['эй', 400, 1000, 0.4])
    expect(r.lyrics.lines[0].start_ms).toBe(400)
  })

  it('takes time from the neighbour when there is no gap', () => {
    const lyrics = base()
    lyrics.lines[0] = {
      id: A, text: 'Раз два', start_ms: 1000, end_ms: 2600, confidence: 0.9,
      words: [
        { text: 'Раз', start_ms: 1000, end_ms: 1800, confidence: 0.9 },
        { text: 'два', start_ms: 1800, end_ms: 2600, confidence: 0.9 },
      ],
    }
    const r = align('Раз и два\nчетыре пять', lyrics)
    expect(words(r, 0)).toEqual([
      ['Раз', 1000, 1400, 0.4],
      ['и', 1400, 1800, 0.4],
      ['два', 1800, 2600, 0.9],
    ])
  })

  it('removes a recognized word the reference does not have', () => {
    const r = align('Раз три\nчетыре пять')
    expect(r.lyrics.lines[0].text).toBe('Раз три')
    expect(r.stats.removed).toBe(1)
    expect(r.lines[0].words).toEqual([
      { kind: 'kept', text: 'Раз' },
      { kind: 'removed', old: 'два' },
      { kind: 'kept', text: 'три' },
    ])
  })

  it('places a missing line into the pause before the next line', () => {
    const r = align('Раз два три\nновая строка тут\nчетыре пять')
    expect(r.lyrics.lines.map((l) => l.id)).toEqual([A, NEW, B])
    expect(words(r, 1)).toEqual([
      ['новая', 3902, 4268, 0.4],
      ['строка', 4268, 4634, 0.4],
      ['тут', 4634, 5000, 0.4],
    ])
    expect(r.lines[1].placed).toBe(true)
  })

  it('lists a missing line that does not fit as unplaced', () => {
    const lyrics = base()
    lyrics.lines[1] = { ...lyrics.lines[1], start_ms: 3901, words: [{ ...lyrics.lines[1].words[0], start_ms: 3901 }, lyrics.lines[1].words[1]] }
    const r = align('Раз два три\nновая строка тут\nчетыре пять', lyrics)
    expect(r.lyrics.lines.map((l) => l.id)).toEqual([A, B])
    expect(r.unplaced).toEqual(['новая строка тут'])
    expect(r.stats.unplaced).toBe(1)
    expect(r.lines[1].placed).toBe(false)
  })

  it('follows the reference line breaks and reuses the best line IDs', () => {
    const r = align('Раз два\nтри четыре пять')
    expect(r.lyrics.lines.map((l) => [l.id, l.text, l.start_ms, l.end_ms, l.confidence])).toEqual([
      [A, 'Раз два', 1000, 2600, 0.9],
      [B, 'три четыре пять', 3000, 7000, 0.3],
    ])
  })

  it('ignores case, ё and punctuation when matching but keeps the reference spelling', () => {
    const r = align('Раз, два — три!\nЧетыре пять.')
    expect(r.stats).toEqual({ kept: 5, replaced: 0, inserted: 0, removed: 0, unplaced: 0 })
    expect(r.lyrics.lines[0].text).toBe('Раз, два три!')
    expect(r.lyrics.lines[1].words[1].text).toBe('пять.')
  })

  it('reports a low match ratio for a different song', () => {
    const r = align('совсем другие слова здесь')
    expect(r.matchRatio).toBeLessThan(LOW_MATCH_RATIO)
  })

  it('spreads the text over the song when nothing was recognized', () => {
    const r = align('раз два', { ...base(), lines: [] })
    expect(words(r, 0)).toEqual([
      ['раз', 0, 5000, 0.4],
      ['два', 5000, 10000, 0.4],
    ])
  })

  it('refuses an empty or too long text', () => {
    expect(alignReference(base(), '[Припев]\n\n')).toEqual({ ok: false, error: 'В эталонном тексте нет слов' })
    const long = alignReference(base(), 'а '.repeat(MAX_ALIGN_WORDS + 1))
    expect(long.ok).toBe(false)
    expect(!long.ok && long.error).toMatch(/слишком длинный/)
  })
})
