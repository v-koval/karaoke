import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  applyLyricsAction,
  createLyricsHistory,
  isLowConfidence,
  LINE_DELETED,
  LINE_DELETED_EMPTY,
  lyricAt,
  lyricsReducer,
  mergeLinesAction,
  splitLineAction,
  timingBounds,
  validateLyrics,
  validateVisualizer,
  WORD_DELETED,
  type LyricsAction,
} from './lyricsReducer'
import { HISTORY_LIMIT } from './scoreReducer'
import type { Lyrics, Visualizer } from './types'

const L1 = '219f3c3b-99b0-4970-a1ed-315f1630bb6b'
const L2 = '7c1d2e3f-4a5b-4c6d-8e7f-9a0b1c2d3e4f'
const NEW = 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee1'

function lyrics(): Lyrics {
  return {
    schema_version: 1,
    duration_ms: 10000,
    language: 'ru',
    lines: [
      {
        id: L1, text: 'Раз два три', start_ms: 1000, end_ms: 4000, confidence: 0.9,
        words: [
          { text: 'Раз', start_ms: 1000, end_ms: 1800, confidence: 0.9 },
          { text: 'два', start_ms: 2000, end_ms: 2600, confidence: 0.4 },
          { text: 'три', start_ms: 3000, end_ms: 3900, confidence: 0.95 },
        ],
      },
      {
        id: L2, text: 'четыре пять', start_ms: 5000, end_ms: 7000, confidence: 0.3,
        words: [
          { text: 'четыре', start_ms: 5000, end_ms: 5900, confidence: 0.8 },
          { text: 'пять', start_ms: 6000, end_ms: 7000, confidence: 0.7 },
        ],
      },
    ],
  }
}

const h0 = () => createLyricsHistory(lyrics())
const run = (action: LyricsAction, state = h0()) => lyricsReducer(state, action)

afterEach(() => vi.restoreAllMocks())

describe('text edits', () => {
  it('edits a line text and records one undo step', () => {
    const next = run({ type: 'line/text', lineId: L1, text: 'Раз, два, три!' })
    expect(next.present.lines[0].text).toBe('Раз, два, три!')
    expect(next.present.lines[0].words).toEqual(lyrics().lines[0].words)
    expect(next.past).toHaveLength(1)
    expect(next.future).toEqual([])
  })

  it('edits a word by position and keeps the line text in step when it was the word join', () => {
    const next = run({ type: 'word/text', lineId: L1, index: 1, text: 'ДВА' })
    expect(next.present.lines[0].words[1]).toEqual({ text: 'ДВА', start_ms: 2000, end_ms: 2600, confidence: 0.4 })
    expect(next.present.lines[0].text).toBe('Раз ДВА три')
  })

  it('rebuilds a hand-edited line text from the words when a word changes', () => {
    let s = run({ type: 'line/text', lineId: L1, text: 'Раз — два — три' })
    s = run({ type: 'word/text', lineId: L1, index: 0, text: 'Рас' }, s)
    expect(s.present.lines[0].text).toBe('Рас два три')
    expect(s.present.lines[0].words[0].text).toBe('Рас')
  })

  it('changes the lyrics language', () => {
    expect(run({ type: 'lyrics/language', language: 'en' }).present.language).toBe('en')
  })

  it('returns the same state for unknown lines, word positions and no-ops', () => {
    const s = h0()
    expect(lyricsReducer(s, { type: 'line/text', lineId: NEW, text: 'x' })).toBe(s)
    expect(lyricsReducer(s, { type: 'word/text', lineId: L1, index: 3, text: 'x' })).toBe(s)
    expect(lyricsReducer(s, { type: 'word/text', lineId: L1, index: -1, text: 'x' })).toBe(s)
    expect(lyricsReducer(s, { type: 'line/text', lineId: L1, text: 'Раз два три' })).toBe(s)
    expect(lyricsReducer(s, { type: 'lyrics/language', language: 'de' as 'ru' })).toBe(s)
    expect(lyricsReducer(s, { type: 'line/text', lineId: L1, text: 'a\u0000b' })).toBe(s)
  })
})

describe('timing edits', () => {
  it('moves a line boundary inside its neighbours and its words', () => {
    const next = run({ type: 'line/timing', lineId: L1, startMs: 500, endMs: 4500 })
    expect(next.present.lines[0]).toMatchObject({ start_ms: 500, end_ms: 4500 })
  })

  it('rejects overlap with the next line, leaving words outside, start >= end and out-of-duration', () => {
    const s = h0()
    const overlap = applyLyricsAction(s, { type: 'line/timing', lineId: L1, endMs: 5200 })
    expect(overlap.history).toBe(s)
    expect(overlap.error).toMatch(/следующ/)
    expect(applyLyricsAction(s, { type: 'line/timing', lineId: L1, endMs: 3500 }).error).toMatch(/слов/)
    expect(applyLyricsAction(s, { type: 'line/timing', lineId: L2, startMs: 7000 }).error).toBeTruthy()
    const outside = applyLyricsAction(s, { type: 'line/timing', lineId: L2, endMs: 10001 })
    expect(outside.history).toBe(s)
    expect(outside.error).toMatch(/длительност/)
    expect(applyLyricsAction(s, { type: 'line/timing', lineId: L2, startMs: 3900 }).error).toMatch(/предыдущ/)
    expect(applyLyricsAction(s, { type: 'line/timing', lineId: L1, startMs: Number.NaN }).history).toBe(s)
    expect(applyLyricsAction(s, { type: 'line/timing', lineId: L1, startMs: 1.5 }).history).toBe(s)
  })

  it('edits a word timing by position and rejects overlaps and leaving the line', () => {
    const next = run({ type: 'word/timing', lineId: L1, index: 1, startMs: 1800, endMs: 3000 })
    expect(next.present.lines[0].words[1]).toMatchObject({ start_ms: 1800, end_ms: 3000, text: 'два', confidence: 0.4 })
    const s = h0()
    expect(applyLyricsAction(s, { type: 'word/timing', lineId: L1, index: 1, startMs: 1700 }).error).toMatch(/предыдущ/)
    expect(applyLyricsAction(s, { type: 'word/timing', lineId: L1, index: 1, endMs: 3100 }).error).toMatch(/следующ/)
    expect(applyLyricsAction(s, { type: 'word/timing', lineId: L1, index: 2, endMs: 4100 }).error).toMatch(/строк/)
    expect(applyLyricsAction(s, { type: 'word/timing', lineId: L1, index: 0, startMs: 900 }).error).toMatch(/строк/)
    expect(applyLyricsAction(s, { type: 'word/timing', lineId: L1, index: 0, endMs: 1000 }).error).toMatch(/начал/)
  })

  it('reports the allowed range for drag handles', () => {
    const l = lyrics()
    expect(timingBounds(l, { lineId: L1, edge: 'start' })).toEqual({ min: 0, max: 1000 })
    expect(timingBounds(l, { lineId: L1, edge: 'end' })).toEqual({ min: 3900, max: 5000 })
    expect(timingBounds(l, { lineId: L2, edge: 'end' })).toEqual({ min: 7000, max: 10000 })
    expect(timingBounds(l, { lineId: L1, index: 1, edge: 'start' })).toEqual({ min: 1800, max: 2599 })
    expect(timingBounds(l, { lineId: L1, index: 1, edge: 'end' })).toEqual({ min: 2001, max: 3000 })
    expect(timingBounds(l, { lineId: L1, index: 2, edge: 'end' })).toEqual({ min: 3001, max: 4000 })
  })
})

describe('split and merge', () => {
  it('splits a line by timing; the new second line gets the given lowercase id', () => {
    const res = applyLyricsAction(h0(), { type: 'line/split', lineId: L1, atMs: 2700, newId: NEW })
    expect(res.error).toBeUndefined()
    expect(res.warnings).toEqual([])
    const [a, b, c] = res.history.present.lines
    expect(a).toMatchObject({ id: L1, text: 'Раз два', start_ms: 1000, end_ms: 2700, confidence: 0.9 })
    expect(a.words.map((w) => w.text)).toEqual(['Раз', 'два'])
    expect(b).toMatchObject({ id: NEW, text: 'три', start_ms: 2700, end_ms: 4000, confidence: 0.9 })
    expect(b.words).toEqual([{ text: 'три', start_ms: 3000, end_ms: 3900, confidence: 0.95 }])
    expect(c.id).toBe(L2)
    expect(validateLyrics(res.history.present)).toEqual([])
  })

  it('allocates a word that straddles the split point by its midpoint and keeps boundaries valid', () => {
    const res = applyLyricsAction(h0(), { type: 'line/split', lineId: L1, atMs: 2200, newId: NEW })
    const [a, b] = res.history.present.lines
    // "два" 2000–2600 has its midpoint at 2300 > 2200: it goes right; the boundary stays at 2200.
    expect(a.words.map((w) => w.text)).toEqual(['Раз'])
    expect(b.words.map((w) => w.text)).toEqual(['два', 'три'])
    expect(a.end_ms).toBe(2000)
    expect(b.start_ms).toBe(2000)
    const res2 = applyLyricsAction(h0(), { type: 'line/split', lineId: L1, atMs: 2400, newId: NEW })
    const [a2, b2] = res2.history.present.lines
    expect(a2.words.map((w) => w.text)).toEqual(['Раз', 'два'])
    expect(a2.end_ms).toBe(2600)
    expect(b2.start_ms).toBe(2600)
    expect(validateLyrics(res.history.present)).toEqual([])
    expect(validateLyrics(res2.history.present)).toEqual([])
  })

  it('puts untimed words on the left line with a warning', () => {
    const l = lyrics()
    l.lines[0].words[2] = { text: 'три', start_ms: 3000, end_ms: 3000, confidence: 0.5 }
    const res = applyLyricsAction(createLyricsHistory(l), { type: 'line/split', lineId: L1, atMs: 2700, newId: NEW })
    const [a, b] = res.history.present.lines
    expect(a.words.map((w) => w.text)).toEqual(['Раз', 'два', 'три'])
    expect(b.words).toEqual([])
    expect(res.warnings).toHaveLength(1)
    expect(res.warnings[0]).toMatch(/без корректного времени/)
  })

  it('builds both halves of a split from their words, even when the stored text diverged', () => {
    const l = lyrics()
    l.lines[0].text = 'Раз-два-три, огонь!' // an older hand edit that no longer maps onto the words
    const res = applyLyricsAction(createLyricsHistory(l), { type: 'line/split', lineId: L1, atMs: 2700, newId: NEW })
    expect(res.applied).toBe(true)
    const [a, b] = res.history.present.lines
    expect([a.text, b.text]).toEqual(['Раз два', 'три'])
  })

  it('splits a line whose word contains a space', () => {
    const l = lyrics()
    l.lines[0].words[0].text = 'при вет'
    l.lines[0].text = 'при вет два три'
    const res = applyLyricsAction(createLyricsHistory(l), { type: 'line/split', lineId: L1, atMs: 2700, newId: NEW })
    expect(res.applied).toBe(true)
    expect(res.history.present.lines.map((x) => x.text)).toEqual(['при вет два', 'три', 'четыре пять'])
  })

  it('refuses a split outside the line, of a line without words, or with a bad or duplicate id', () => {
    const s = h0()
    expect(applyLyricsAction(s, { type: 'line/split', lineId: L1, atMs: 1000, newId: NEW }).history).toBe(s)
    expect(applyLyricsAction(s, { type: 'line/split', lineId: L1, atMs: 4000, newId: NEW }).history).toBe(s)
    expect(applyLyricsAction(s, { type: 'line/split', lineId: L1, atMs: 2700, newId: NEW.toUpperCase() }).history).toBe(s)
    expect(applyLyricsAction(s, { type: 'line/split', lineId: L1, atMs: 2700, newId: L2 }).history).toBe(s)
    const l = lyrics()
    l.lines[0].words = []
    const empty = createLyricsHistory(l)
    expect(applyLyricsAction(empty, { type: 'line/split', lineId: L1, atMs: 2700, newId: NEW }).history).toBe(empty)
  })

  it('splitLineAction makes a lowercase crypto.randomUUID id', () => {
    vi.spyOn(crypto, 'randomUUID').mockReturnValue('AAAAAAAA-BBBB-4CCC-8DDD-EEEEEEEEEEE1' as ReturnType<Crypto['randomUUID']>)
    expect(splitLineAction(L1, 2700)).toEqual({ type: 'line/split', lineId: L1, atMs: 2700, newId: NEW })
  })

  it('merges a line with the next: one space, every word preserved, boundaries spanning both', () => {
    const next = run(mergeLinesAction(L1))
    expect(next.present.lines).toHaveLength(1)
    const [m] = next.present.lines
    expect(m).toMatchObject({ id: L1, text: 'Раз два три четыре пять', start_ms: 1000, end_ms: 7000, confidence: 0.3 })
    expect(m.words).toEqual([...lyrics().lines[0].words, ...lyrics().lines[1].words])
    expect(validateLyrics(next.present)).toEqual([])
  })

  it('trims around the joining space and refuses to merge the last line', () => {
    let s = run({ type: 'line/text', lineId: L1, text: 'Раз два три  ' })
    s = run({ type: 'line/text', lineId: L2, text: ' четыре пять' }, s)
    expect(run(mergeLinesAction(L1), s).present.lines[0].text).toBe('Раз два три четыре пять')
    const h = h0()
    expect(lyricsReducer(h, mergeLinesAction(L2))).toBe(h)
  })

  it('split then merge restores the words and texts', () => {
    const split = run({ type: 'line/split', lineId: L1, atMs: 2700, newId: NEW })
    const merged = run(mergeLinesAction(L1), split)
    expect(merged.present.lines[0]).toEqual({ ...lyrics().lines[0], confidence: 0.9 })
  })
})

describe('history', () => {
  it('undoes and redoes; a new edit clears redo', () => {
    let s = run({ type: 'line/text', lineId: L1, text: 'A' })
    s = run({ type: 'line/text', lineId: L1, text: 'B' }, s)
    s = run({ type: 'history/undo' }, s)
    expect(s.present.lines[0].text).toBe('A')
    s = run({ type: 'history/redo' }, s)
    expect(s.present.lines[0].text).toBe('B')
    s = run({ type: 'history/undo' }, s)
    s = run({ type: 'line/text', lineId: L1, text: 'C' }, s)
    expect(s.future).toEqual([])
    const empty = h0()
    expect(run({ type: 'history/undo' }, empty)).toBe(empty)
    expect(run({ type: 'history/redo' }, empty)).toBe(empty)
  })

  it(`keeps at most ${HISTORY_LIMIT} undo steps`, () => {
    let s = h0()
    for (let i = 0; i < HISTORY_LIMIT + 5; i++) s = run({ type: 'line/text', lineId: L1, text: `t${i}` }, s)
    expect(s.past).toHaveLength(HISTORY_LIMIT)
  })

  it('reset replaces the document and clears history', () => {
    const s = run({ type: 'history/reset', lyrics: lyrics() }, run({ type: 'line/text', lineId: L1, text: 'A' }))
    expect(s).toEqual(h0())
  })
})

describe('validateLyrics', () => {
  it('accepts valid lyrics', () => {
    expect(validateLyrics(lyrics())).toEqual([])
  })

  it('reports root, ordering, overlap and word placement with canonical paths', () => {
    const l = lyrics()
    l.duration_ms = 0
    l.language = 'de' as 'ru'
    expect(validateLyrics(l).map((e) => e.path)).toEqual(expect.arrayContaining(['$.duration_ms', '$.language']))
    const o = lyrics()
    o.lines[1].start_ms = 3500
    expect(validateLyrics(o)).toContainEqual(expect.objectContaining({ document: 'lyrics', path: '$.lines[1].start_ms' }))
    const w = lyrics()
    w.lines[0].words[1].start_ms = 1700
    expect(validateLyrics(w).map((e) => e.path)).toContain('$.lines[0].words[1].start_ms')
    const out = lyrics()
    out.lines[0].words[2].end_ms = 4100
    expect(validateLyrics(out).map((e) => e.path)).toContain('$.lines[0].words[2].end_ms')
    const t = lyrics()
    t.lines[1].end_ms = 10500
    expect(validateLyrics(t).map((e) => e.path)).toContain('$.lines[1].end_ms')
    const c = lyrics()
    c.lines[0].words[0].confidence = Number.NaN
    c.lines[1].confidence = 1.5
    expect(validateLyrics(c).map((e) => e.path)).toEqual(
      expect.arrayContaining(['$.lines[0].words[0].confidence', '$.lines[1].confidence']))
    const d = lyrics()
    d.lines[1].id = L1
    expect(validateLyrics(d).map((e) => e.path)).toContain('$.lines[1].id')
    const z = lyrics()
    z.lines[0].words[0].end_ms = 1000
    expect(validateLyrics(z).map((e) => e.path)).toContain('$.lines[0].words[0].end_ms')
  })
})

describe('validateVisualizer', () => {
  const vis = (): Visualizer => ({ schema_version: 1, theme: 'dark', background: '#000000', foreground: '#FFFFFF', show_wave: true })
  it('accepts exact #RRGGBB colours and an optional lowercase cover uuid', () => {
    expect(validateVisualizer(vis())).toEqual([])
    expect(validateVisualizer({ ...vis(), cover_asset: NEW })).toEqual([])
  })
  it('reports bad theme, colours and cover', () => {
    const errs = validateVisualizer({ ...vis(), theme: 'neon' as 'dark', background: '#fff', foreground: 'red', cover_asset: 'x' })
    expect(errs.map((e) => e.path).sort()).toEqual(['$.background', '$.cover_asset', '$.foreground', '$.theme'])
    expect(errs.every((e) => e.document === 'visualizer')).toBe(true)
  })
  it('accepts an absent, image or overlay cover_style', () => {
    expect(validateVisualizer({ ...vis(), cover_style: 'image' })).toEqual([])
    expect(validateVisualizer({ ...vis(), cover_asset: NEW, cover_style: 'overlay' })).toEqual([])
  })
  it('rejects any other cover_style', () => {
    for (const bad of ['blur', '', 'Overlay', 1, null]) {
      const errs = validateVisualizer({ ...vis(), cover_style: bad as 'image' })
      expect(errs.map((e) => e.path)).toEqual(['$.cover_style'])
    }
  })
})

describe('confidence and media time lookup', () => {
  it('flags confidence below 0.5', () => {
    expect(isLowConfidence(0.49)).toBe(true)
    expect(isLowConfidence(0.5)).toBe(false)
  })
  it('finds the active line and word for a media time', () => {
    const l = lyrics()
    expect(lyricAt(l, 500)).toEqual({ line: -1, word: -1 })
    expect(lyricAt(l, 1000)).toEqual({ line: 0, word: 0 })
    expect(lyricAt(l, 1900)).toEqual({ line: 0, word: -1 })
    expect(lyricAt(l, 3950)).toEqual({ line: 0, word: -1 })
    expect(lyricAt(l, 4500)).toEqual({ line: -1, word: -1 })
    expect(lyricAt(l, 6500)).toEqual({ line: 1, word: 1 })
    expect(lyricAt(l, 7000)).toEqual({ line: -1, word: -1 })
    expect(lyricAt(l, null)).toEqual({ line: -1, word: -1 })
  })
})

describe('word and line deletion and merging', () => {
  it('merges a word with the next one without a space', () => {
    const res = applyLyricsAction(h0(), { type: 'word/merge', lineId: L1, index: 1 })
    expect(res.applied).toBe(true)
    const line = res.history.present.lines[0]
    expect(line.words).toEqual([
      { text: 'Раз', start_ms: 1000, end_ms: 1800, confidence: 0.9 },
      { text: 'дватри', start_ms: 2000, end_ms: 3900, confidence: 0.4 },
    ])
    expect(line.text).toBe('Раз дватри')
    expect(line.start_ms).toBe(1000)
    expect(line.end_ms).toBe(4000)
    expect(validateLyrics(res.history.present)).toEqual([])
  })

  it('refuses to merge the last word of a line', () => {
    const s = h0()
    const res = applyLyricsAction(s, { type: 'word/merge', lineId: L1, index: 2 })
    expect(res.history).toBe(s)
    expect(res.error).toMatch(/последнее слово/)
  })

  it('deletes a word, rebuilds the line text and keeps every timing', () => {
    const res = applyLyricsAction(h0(), { type: 'word/delete', lineId: L1, index: 0 })
    const line = res.history.present.lines[0]
    expect(line.words).toEqual(lyrics().lines[0].words.slice(1))
    expect(line.text).toBe('два три')
    expect([line.start_ms, line.end_ms]).toEqual([1000, 4000])
    expect(res.warnings).toEqual([WORD_DELETED])
  })

  it('reports a deleted line so it can be undone', () => {
    const res = applyLyricsAction(h0(), { type: 'line/delete', lineId: L1 })
    expect(res.warnings).toEqual([LINE_DELETED])
  })

  it('refuses to merge words whose timings are inconsistent', () => {
    const l = lyrics()
    l.lines[0].words[2] = { text: 'три', start_ms: 1500, end_ms: 1700, confidence: 0.9 } // out of order
    const s = createLyricsHistory(l)
    const res = applyLyricsAction(s, { type: 'word/merge', lineId: L1, index: 1 })
    expect(res.history).toBe(s)
    expect(res.error).toMatch(/^Слова нельзя объединить: /)
  })

  it('rebuilds the merged line text from its words', () => {
    const l = lyrics()
    l.lines[1].text = 'Четыре, пять!'
    const res = applyLyricsAction(createLyricsHistory(l), mergeLinesAction(L1))
    expect(res.history.present.lines[0].text).toBe('Раз два три четыре пять')
  })

  it('refuses to merge a line without words into a line with words, so its text is not lost', () => {
    const l = lyrics()
    l.lines[0].words = []
    l.lines[0].text = 'ля-ля'
    const s = createLyricsHistory(l)
    const res = applyLyricsAction(s, mergeLinesAction(L1))
    expect(res.history).toBe(s)
    expect(res.error).toMatch(/без слов/)
    const both = lyrics()
    both.lines[0].words = []
    both.lines[0].text = 'ля-ля'
    both.lines[1].words = []
    both.lines[1].text = 'ла'
    expect(applyLyricsAction(createLyricsHistory(both), mergeLinesAction(L1)).history.present.lines[0].text).toBe('ля-ля ла')
  })

  it('deletes a word whose text is cleared and says it can be undone', () => {
    const res = applyLyricsAction(h0(), { type: 'word/text', lineId: L1, index: 1, text: '   ' })
    expect(res.applied).toBe(true)
    expect(res.warnings).toEqual([WORD_DELETED])
    expect(res.history.present.lines[0].words.map((w) => w.text)).toEqual(['Раз', 'три'])
    expect(res.history.present.lines[0].text).toBe('Раз три')
  })

  it('removes the line when its last word is deleted', () => {
    let res = applyLyricsAction(h0(), { type: 'word/delete', lineId: L2, index: 0 })
    res = applyLyricsAction(res.history, { type: 'word/text', lineId: L2, index: 0, text: '' })
    expect(res.history.present.lines.map((l) => l.id)).toEqual([L1])
    expect(res.warnings).toEqual([LINE_DELETED_EMPTY])
  })

  it('deletes lines, including the last remaining one', () => {
    let s = run({ type: 'line/delete', lineId: L1 })
    expect(s.present.lines.map((l) => l.id)).toEqual([L2])
    s = run({ type: 'line/delete', lineId: L2 }, s)
    expect(s.present.lines).toEqual([])
    expect(validateLyrics(s.present)).toEqual([])
  })

  it('refuses unknown lines and word positions', () => {
    const s = h0()
    expect(applyLyricsAction(s, { type: 'line/delete', lineId: NEW }).error).toBe('Строка не найдена')
    expect(applyLyricsAction(s, { type: 'word/delete', lineId: L1, index: 3 }).error).toBe('Слово не найдено')
    expect(applyLyricsAction(s, { type: 'word/delete', lineId: L1, index: 0.5 }).error).toBe('Слово не найдено')
    expect(applyLyricsAction(s, { type: 'word/merge', lineId: L1, index: -1 }).error).toBe('Слово не найдено')
  })

  it('undoes every new action back to the original document', () => {
    const actions: LyricsAction[] = [
      { type: 'word/merge', lineId: L1, index: 0 },
      { type: 'word/delete', lineId: L1, index: 2 },
      { type: 'word/text', lineId: L2, index: 1, text: '' },
      { type: 'line/delete', lineId: L2 },
    ]
    for (const action of actions) {
      const done = run(action)
      expect(done.past).toHaveLength(1)
      expect(run({ type: 'history/undo' }, done).present).toEqual(lyrics())
    }
  })
})

describe('inserting a word', () => {
  it('inserts an empty word after the given one and splits its time in half', () => {
    const res = applyLyricsAction(h0(), { type: 'word/insert', lineId: L1, index: 0 })
    expect(res.applied).toBe(true)
    const line = res.history.present.lines[0]
    expect(line.words).toEqual([
      { text: 'Раз', start_ms: 1000, end_ms: 1400, confidence: 0.9 },
      { text: '', start_ms: 1400, end_ms: 1800, confidence: 1 },
      ...lyrics().lines[0].words.slice(1),
    ])
    expect(line.text).toBe('Раз два три')
    expect([line.start_ms, line.end_ms]).toEqual([1000, 4000])
    expect(validateLyrics(res.history.present)).toEqual([])
  })

  it('rounds an odd duration down for the first half', () => {
    const l = lyrics()
    l.lines[0].words[2].end_ms = 3901
    l.lines[0].words[2].start_ms = 3000
    const res = applyLyricsAction(createLyricsHistory(l), { type: 'word/insert', lineId: L1, index: 2 })
    const words = res.history.present.lines[0].words
    expect([words[2].start_ms, words[2].end_ms, words[3].start_ms, words[3].end_ms]).toEqual([3000, 3450, 3450, 3901])
  })

  it('refuses words too short or untimed to share their time', () => {
    for (const [start, end] of [[2000, 2001], [2000, 2000]]) {
      const l = lyrics()
      l.lines[0].words[1] = { ...l.lines[0].words[1], start_ms: start, end_ms: end }
      const s = createLyricsHistory(l)
      const res = applyLyricsAction(s, { type: 'word/insert', lineId: L1, index: 1 })
      expect(res.history).toBe(s)
      expect(res.error).toMatch(/слишком короткое/)
    }
    expect(applyLyricsAction(h0(), { type: 'word/insert', lineId: L1, index: 3 }).error).toBe('Слово не найдено')
  })

  it('undoes an insertion', () => {
    const done = run({ type: 'word/insert', lineId: L2, index: 1 })
    expect(run({ type: 'history/undo' }, done).present).toEqual(lyrics())
  })
})
