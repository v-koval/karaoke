import { describe, expect, it } from 'vitest'
import { alignSequences, levenshtein, normalizeWord, parseReference } from './lyricsAlign'

describe('normalizeWord', () => {
  it('lowercases, folds ё and strips edge punctuation', () => {
    expect(normalizeWord('Ещё,')).toBe('еще')
    expect(normalizeWord('«Лист»!')).toBe('лист')
    expect(normalizeWord("don't")).toBe("don't")
    expect(normalizeWord('кто-то')).toBe('кто-то')
    expect(normalizeWord('—')).toBe('')
  })
})

describe('parseReference', () => {
  it('drops LRC tags, section labels, repeat marks and blank lines', () => {
    const text = '[Припев]\r\n[00:01.00]Раз два три\n\n(x2)\n[00:05.00][00:30.12] четыре — пять\nх3\n[Chorus: Band]\n'
    expect(parseReference(text)).toEqual([
      ['Раз', 'два', 'три'],
      ['четыре', 'пять'],
    ])
  })

  it('returns nothing for empty text', () => {
    expect(parseReference(' \n[Куплет]\n')).toEqual([])
  })
})

describe('levenshtein', () => {
  it('counts edits', () => {
    expect(levenshtein('лист', 'лист')).toBe(0)
    expect(levenshtein('лист', 'листья')).toBe(2)
    expect(levenshtein('', 'abc')).toBe(3)
  })
})

describe('alignSequences', () => {
  it('matches, substitutes, deletes and inserts', () => {
    expect(alignSequences(['a', 'b', 'c'], ['a', 'x', 'c'])).toEqual([
      { kind: 'match', a: 0, b: 0 },
      { kind: 'sub', a: 1, b: 1 },
      { kind: 'match', a: 2, b: 2 },
    ])
    expect(alignSequences(['a', 'b', 'c'], ['a', 'c'])).toEqual([
      { kind: 'match', a: 0, b: 0 },
      { kind: 'del', a: 1 },
      { kind: 'match', a: 2, b: 1 },
    ])
    expect(alignSequences(['a', 'c'], ['a', 'b', 'c'])).toEqual([
      { kind: 'match', a: 0, b: 0 },
      { kind: 'ins', b: 1 },
      { kind: 'match', a: 1, b: 2 },
    ])
    expect(alignSequences([], ['a'])).toEqual([{ kind: 'ins', b: 0 }])
    expect(alignSequences(['a'], [])).toEqual([{ kind: 'del', a: 0 }])
  })
})
