// Aligns a reference lyrics text with the recognized (Whisper) words: the
// reference supplies the words and the line breaks, Whisper the timings.
// Pure functions; no React, no network. See
// docs/superpowers/specs/2026-12-10-lyrics-reference-text-design.md.

const LRC_TAG = /\[\d{1,3}:\d{2}(?:[.:]\d{1,3})?\]/g
const SECTION_LINE = /^\[[^\]]*\]$/
const REPEAT_LINE = /^\(?\s*[xх×]\s*\d+\s*\)?$/i
const EDGE_PUNCTUATION = /^[^\p{L}\p{M}\p{N}]+|[^\p{L}\p{M}\p{N}]+$/gu

/** The comparison form of a word: NFC, lower case, ё→е, no punctuation at the edges. */
export function normalizeWord(word: string): string {
  return word.normalize('NFC').toLowerCase().replace(/ё/g, 'е').replace(EDGE_PUNCTUATION, '')
}

/**
 * Splits a pasted or found text into karaoke lines of words. Drops LRC time
 * tags, whole-line labels like [Припев], repeat marks like (x2), blank lines
 * and tokens with no letters or digits (a lone dash).
 */
export function parseReference(text: string): string[][] {
  const lines: string[][] = []
  for (const raw of text.replace(/\r\n?/g, '\n').split('\n')) {
    const line = raw.replace(LRC_TAG, '').trim()
    if (line === '' || SECTION_LINE.test(line) || REPEAT_LINE.test(line)) continue
    const words = line.split(/\s+/).filter((w) => normalizeWord(w) !== '')
    if (words.length > 0) lines.push(words)
  }
  return lines
}

export function levenshtein(a: string, b: string): number {
  if (a === b) return 0
  let prev = Array.from({ length: b.length + 1 }, (_, j) => j)
  for (let i = 1; i <= a.length; i++) {
    const cur = [i]
    for (let j = 1; j <= b.length; j++) {
      cur[j] = Math.min(prev[j] + 1, cur[j - 1] + 1, prev[j - 1] + (a[i - 1] === b[j - 1] ? 0 : 1))
    }
    prev = cur
  }
  return prev[b.length]
}

const substitutionCost = (a: string, b: string) => (a === b ? 0 : levenshtein(a, b) / Math.max(a.length, b.length, 1))

export type AlignOp = { kind: 'match' | 'sub'; a: number; b: number } | { kind: 'del'; a: number } | { kind: 'ins'; b: number }

/**
 * Global (Needleman–Wunsch) alignment of two normalized word sequences: a
 * match costs 0, a substitution the normalized edit distance (0..1), a gap 1.
 * Ties prefer the diagonal, then a deletion. Returns the operations in order.
 */
export function alignSequences(a: readonly string[], b: readonly string[]): AlignOp[] {
  const n = a.length
  const m = b.length
  const DIAG = 1
  const UP = 2
  const LEFT = 3
  const width = m + 1
  const dir = new Uint8Array((n + 1) * width)
  let prev = new Float64Array(width)
  for (let j = 1; j <= m; j++) {
    prev[j] = j
    dir[j] = LEFT
  }
  for (let i = 1; i <= n; i++) {
    const cur = new Float64Array(width)
    cur[0] = i
    dir[i * width] = UP
    for (let j = 1; j <= m; j++) {
      let best = prev[j - 1] + substitutionCost(a[i - 1], b[j - 1])
      let d = DIAG
      if (prev[j] + 1 < best) {
        best = prev[j] + 1
        d = UP
      }
      if (cur[j - 1] + 1 < best) {
        best = cur[j - 1] + 1
        d = LEFT
      }
      cur[j] = best
      dir[i * width + j] = d
    }
    prev = cur
  }
  const ops: AlignOp[] = []
  let i = n
  let j = m
  while (i > 0 || j > 0) {
    const d = dir[i * width + j]
    if (d === DIAG) {
      i--
      j--
      ops.push({ kind: a[i] === b[j] ? 'match' : 'sub', a: i, b: j })
    } else if (d === UP) {
      i--
      ops.push({ kind: 'del', a: i })
    } else {
      j--
      ops.push({ kind: 'ins', b: j })
    }
  }
  return ops.reverse()
}
