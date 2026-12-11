import { describe, expect, it } from 'vitest'
import { applyLyricsAction, createLyricsHistory, REFERENCE_APPLIED } from './lyricsReducer'
import type { Lyrics } from './types'

const A = '219f3c3b-99b0-4970-a1ed-315f1630bb6b'
const doc = (text: string): Lyrics => ({
  schema_version: 1, duration_ms: 4000, language: 'ru',
  lines: [{ id: A, text, start_ms: 0, end_ms: 500, confidence: 0.9, words: [{ text, start_ms: 0, end_ms: 500, confidence: 0.9 }] }],
})

describe('lyrics/replace', () => {
  it('replaces the document as one undo step', () => {
    const h0 = createLyricsHistory(doc('Привет'))
    const r = applyLyricsAction(h0, { type: 'lyrics/replace', lyrics: doc('Пока') })
    expect(r.applied).toBe(true)
    expect(r.warnings).toEqual([REFERENCE_APPLIED])
    expect(r.history.present.lines[0].text).toBe('Пока')
    expect(r.history.past).toHaveLength(1)
    const undone = applyLyricsAction(r.history, { type: 'history/undo' })
    expect(undone.history.present).toEqual(doc('Привет'))
  })

  it('refuses an invalid document', () => {
    const h0 = createLyricsHistory(doc('Привет'))
    const bad = { ...doc('Пока'), lines: [{ ...doc('Пока').lines[0], end_ms: 9000 }] }
    const r = applyLyricsAction(h0, { type: 'lyrics/replace', lyrics: bad })
    expect(r.applied).toBe(false)
    expect(r.history).toBe(h0)
    expect(r.error).toMatch(/^Текст не применён/)
  })

  it('refuses another duration', () => {
    const h0 = createLyricsHistory(doc('Привет'))
    const r = applyLyricsAction(h0, { type: 'lyrics/replace', lyrics: { ...doc('Пока'), duration_ms: 5000 } })
    expect(r.applied).toBe(false)
    expect(r.history).toBe(h0)
    expect(r.error).toBe('Текст не применён: длительность не совпадает с песней')
  })

  it('clears the redo stack', () => {
    const edited = applyLyricsAction(createLyricsHistory(doc('Привет')), { type: 'lyrics/replace', lyrics: doc('Пока') })
    const undone = applyLyricsAction(edited.history, { type: 'history/undo' })
    expect(undone.history.future).toHaveLength(1)
    const r = applyLyricsAction(undone.history, { type: 'lyrics/replace', lyrics: doc('Здравствуй') })
    expect(r.applied).toBe(true)
    expect(r.history.future).toEqual([])
    expect(r.history.past).toHaveLength(1)
  })
})
