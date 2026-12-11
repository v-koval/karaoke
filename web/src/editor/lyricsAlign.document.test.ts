import { describe, expect, it } from 'vitest'
import { alignReference, LOW_MATCH_RATIO, MAX_ALIGN_WORDS, type AlignmentResult } from './lyricsAlign'
import { validateLyrics } from './lyricsReducer'
import type { Lyrics } from './types'

const A = '219f3c3b-99b0-4970-a1ed-315f1630bb6b'
const B = '7c1d2e3f-4a5b-4c6d-8e7f-9a0b1c2d3e4f'
/** The n-th id a test's makeId returns. */
const NEW = (n: number) => `00000000-0000-4000-8000-${String(n).padStart(12, '0')}`
/** A fresh makeId that returns unique ids, like newId. */
function ids() {
  let n = 0
  return () => NEW(++n)
}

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

const align = (ref: string, lyrics = base()) => ok(alignReference(lyrics, ref, ids()))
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
    expect(r.lyrics.lines.map((l) => l.id)).toEqual([A, NEW(1), B])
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
    expect(r.stats.unplaced).toBe(3)
    expect(r.stats.inserted).toBe(0)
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

  it('gives a new id when the best source line is already taken', () => {
    const C = '3b2a1c0d-9e8f-4a7b-8c6d-5e4f3a2b1c0d'
    const D = '4c3b2a1d-0f9e-4b8a-9d7c-6f5e4d3c2b1a'
    const w = (text: string, start: number, confidence: number) => ({ text, start_ms: start, end_ms: start + 500, confidence })
    const lyrics: Lyrics = {
      schema_version: 1, duration_ms: 10000, language: 'ru',
      lines: [
        { id: C, text: 'a b c d', start_ms: 1000, end_ms: 3000, confidence: 0.9, words: [w('a', 1000, 0.9), w('b', 1500, 0.9), w('c', 2000, 0.9), w('d', 2500, 0.9)] },
        { id: D, text: 'e f', start_ms: 4000, end_ms: 5000, confidence: 0.7, words: [w('e', 4000, 0.9), w('f', 4500, 0.9)] },
      ],
    }
    const r = align('a b\nc d e\nf', lyrics)
    expect(r.lyrics.lines.map((l) => [l.id, l.text, l.confidence])).toEqual([
      [C, 'a b', 0.9],
      [NEW(1), 'c d e', 1],
      [D, 'f', 0.7],
    ])
  })

  it('leaves recognized punctuation-only words out of the alignment', () => {
    const lyrics = base()
    lyrics.lines[0] = {
      id: A, text: 'раз — два', start_ms: 1000, end_ms: 2600, confidence: 0.9,
      words: [
        { text: 'раз', start_ms: 1000, end_ms: 1800, confidence: 0.9 },
        { text: '—', start_ms: 1800, end_ms: 2000, confidence: 0.9 },
        { text: 'два', start_ms: 2000, end_ms: 2600, confidence: 0.9 },
      ],
    }
    const r = align('раз и два\nчетыре пять', lyrics)
    expect(words(r, 0)).toEqual([
      ['раз', 1000, 1800, 0.9],
      ['и', 1800, 2000, 0.4],
      ['два', 2000, 2600, 0.9],
    ])
    expect(r.stats).toEqual({ kept: 4, replaced: 0, inserted: 1, removed: 1, unplaced: 0 })
    expect(r.lines[0].words).toEqual([
      { kind: 'kept', text: 'раз' },
      { kind: 'removed', old: '—' },
      { kind: 'inserted', text: 'и' },
      { kind: 'kept', text: 'два' },
    ])
  })

  it('shows a recognized line without words as removed', () => {
    const lyrics = base()
    lyrics.lines.splice(1, 0, { id: '6a5b4c3d-2e1f-4a0b-9c8d-7e6f5a4b3c2d', text: 'ля  ля', start_ms: 4000, end_ms: 4500, confidence: 0.5, words: [] })
    const r = align('Раз два три\nчетыре пять', lyrics)
    expect(r.lyrics).toEqual(base())
    expect(r.stats).toEqual({ kept: 5, replaced: 0, inserted: 0, removed: 2, unplaced: 0 })
    expect(r.lines[0].words).toEqual([
      { kind: 'kept', text: 'Раз' },
      { kind: 'kept', text: 'два' },
      { kind: 'kept', text: 'три' },
      { kind: 'removed', old: 'ля' },
      { kind: 'removed', old: 'ля' },
    ])
  })

  it('ignores an empty recognized word (one just inserted in the editor)', () => {
    const lyrics = base()
    lyrics.lines[0].words.splice(1, 0, { text: '', start_ms: 1800, end_ms: 2000, confidence: 0.4 })
    const r = align('Раз два три\nчетыре пять', lyrics)
    expect(r.lyrics).toEqual(base())
    expect(r.stats).toEqual({ kept: 5, replaced: 0, inserted: 0, removed: 0, unplaced: 0 })
    expect(r.lines[0].words).toEqual([
      { kind: 'kept', text: 'Раз' },
      { kind: 'kept', text: 'два' },
      { kind: 'kept', text: 'три' },
    ])
  })

  it('does not cut the anchors when the words would not fit anyway', () => {
    const lyrics: Lyrics = {
      schema_version: 1, duration_ms: 10000, language: 'ru',
      lines: [{
        id: A, text: 'а б', start_ms: 100, end_ms: 108, confidence: 0.9,
        words: [
          { text: 'а', start_ms: 100, end_ms: 104, confidence: 0.9 },
          { text: 'б', start_ms: 104, end_ms: 108, confidence: 0.8 },
        ],
      }],
    }
    const r = align('а x y z w v б', lyrics)
    expect(words(r, 0)).toEqual([
      ['а', 100, 104, 0.9],
      ['б', 104, 108, 0.8],
    ])
    expect(r.stats).toEqual({ kept: 2, replaced: 0, inserted: 0, removed: 0, unplaced: 5 })
    expect(r.unplaced).toEqual(['«x y z w v» в строке «а x y z w v б»'])
    expect(r.lines[0].placed).toBe(false)
  })

  it('aligns 3000 against 3000 words quickly', () => {
    const vocab = Array.from({ length: 300 }, (_, k) => `слово${k}`)
    const n = 3000
    const perLine = 6
    const lines: Lyrics['lines'] = []
    for (let l = 0; l < n / perLine; l++) {
      const ws = Array.from({ length: perLine }, (_, k) => {
        const i = l * perLine + k
        return { text: vocab[(i * 7) % 300], start_ms: i * 100, end_ms: i * 100 + 80, confidence: 0.9 }
      })
      lines.push({ id: `11111111-0000-4000-8000-${String(l).padStart(12, '0')}`, text: ws.map((w) => w.text).join(' '), start_ms: ws[0].start_ms, end_ms: ws[perLine - 1].end_ms, confidence: 0.9, words: ws })
    }
    const lyrics: Lyrics = { schema_version: 1, duration_ms: n * 100 + 1000, language: 'ru', lines }
    const ref: string[] = []
    for (let l = 0; l < n / perLine; l++) {
      ref.push(Array.from({ length: perLine }, (_, k) => {
        const i = l * perLine + k
        return vocab[(i * 7 + (i % 10 === 0 ? 1 : 0)) % 300]
      }).join(' '))
    }
    const t0 = performance.now()
    const r = align(ref.join('\n'), lyrics)
    expect(performance.now() - t0).toBeLessThan(3000)
    expect(r.lyrics.lines).toHaveLength(n / perLine)
  })

  it('refuses an empty or too long text', () => {
    expect(alignReference(base(), '[Припев]\n\n')).toEqual({ ok: false, error: 'В эталонном тексте нет слов' })
    const long = alignReference(base(), 'а '.repeat(MAX_ALIGN_WORDS + 1))
    expect(long.ok).toBe(false)
    expect(!long.ok && long.error).toMatch(/слишком длинный/)
  })
})
