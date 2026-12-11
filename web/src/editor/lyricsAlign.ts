import { validateLyrics } from './lyricsReducer'
import { newId } from './scoreReducer'
import type { Line, Lyrics, Word } from './types'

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

export const MAX_ALIGN_WORDS = 3000
/** Confidence of a word whose time was computed (below LOW_CONFIDENCE, so the editor highlights it). */
export const ESTIMATED_CONFIDENCE = 0.4
/** Longest time given to one word placed into a pause between lines. */
export const MAX_ESTIMATED_WORD_MS = 600
/** Below this share of matched reference words the preview warns about another song or version. */
export const LOW_MATCH_RATIO = 0.4

export type PreviewWord =
  | { kind: 'kept'; text: string }
  | { kind: 'replaced'; text: string; old: string }
  | { kind: 'inserted'; text: string }
  | { kind: 'removed'; old: string }

export interface PreviewLine {
  words: PreviewWord[]
  /** False when none of the line's words could be placed. */
  placed: boolean
}

export interface AlignmentStats {
  kept: number
  replaced: number
  inserted: number
  removed: number
  unplaced: number
}

export type AlignmentResult =
  | { ok: false; error: string }
  | { ok: true; lyrics: Lyrics; matchRatio: number; stats: AlignmentStats; lines: PreviewLine[]; unplaced: string[] }

interface Item {
  line: number
  text: string
  kind: 'kept' | 'replaced' | 'inserted'
  srcLine?: Line
  srcWord?: Word
  start: number
  end: number
  estimated: boolean
  dropped: boolean
}

function wordConfidence(it: Item): number {
  if (it.kind === 'inserted' || it.estimated) return ESTIMATED_CONFIDENCE
  if (it.kind === 'replaced') return 1
  return it.srcWord!.confidence
}

/**
 * Gives every unpaired reference word a time. Paired words ("anchors") keep
 * Whisper's time. Words between two anchors of one line share the gap;
 * between lines, a line's tail goes right after the left anchor, and unanchored
 * lines plus the next line's head go right before the right anchor, each
 * word getting at most MAX_ESTIMATED_WORD_MS. When there is no room: first the
 * unanchored lines are given up, then half of the neighbouring anchor is
 * borrowed, then the words are given up. Given-up text goes to `unplaced`.
 */
function placeUnpaired(items: Item[], refLines: string[][], duration: number, unplaced: string[]) {
  const lineText = (li: number) => refLines[li].join(' ')
  const place = (run: Item[], start: number, slot: number) =>
    run.forEach((it, i) => {
      it.start = start + i * slot
      it.end = start + (i + 1) * slot
      it.estimated = true
    })
  const dropLines = (run: Item[]) => {
    for (const li of new Set(run.map((it) => it.line))) unplaced.push(lineText(li))
    run.forEach((it) => (it.dropped = true))
  }
  const dropWords = (run: Item[]) => {
    for (const li of new Set(run.map((it) => it.line))) {
      const lost = run.filter((it) => it.line === li).map((it) => it.text).join(' ')
      unplaced.push(`«${lost}» в строке «${lineText(li)}»`)
    }
    run.forEach((it) => (it.dropped = true))
  }
  const stealEnd = (p: Item) => {
    if (p.end - p.start < 2) return
    p.end = p.start + Math.floor((p.end - p.start) / 2)
    p.estimated = true
  }
  const stealStart = (q: Item) => {
    if (q.end - q.start < 2) return
    q.start = q.start + Math.floor((q.end - q.start) / 2)
    q.estimated = true
  }
  const fit = (tail: Item[], middle: Item[], head: Item[], p: Item | null, q: Item | null): boolean => {
    const count = tail.length + middle.length + head.length
    if (count === 0) return true
    const from = p ? p.end : 0
    const to = q ? q.start : duration
    if (to - from < count) return false
    const slot = Math.min(MAX_ESTIMATED_WORD_MS, Math.floor((to - from) / count))
    place(tail, from, slot)
    if (q) place([...middle, ...head], to - (middle.length + head.length) * slot, slot)
    else place(middle, from + tail.length * slot, slot)
    return true
  }
  const placeRun = (run: Item[], p: Item | null, q: Item | null) => {
    if (p && q && p.line === q.line) {
      if (q.start - p.end < run.length) stealEnd(p)
      if (q.start - p.end < run.length) stealStart(q)
      if (q.start - p.end < run.length) dropWords(run)
      else place(run, p.end, Math.floor((q.start - p.end) / run.length))
      return
    }
    const tail = run.filter((it) => p !== null && it.line === p.line)
    const head = run.filter((it) => q !== null && it.line === q.line)
    const middle = run.filter((it) => !tail.includes(it) && !head.includes(it))
    if (fit(tail, middle, head, p, q)) return
    dropLines(middle)
    if (fit(tail, [], head, p, q)) return
    if (tail.length > 0 && p) stealEnd(p)
    if (head.length > 0 && q) stealStart(q)
    if (fit(tail, [], head, p, q)) return
    dropWords([...tail, ...head])
  }

  if (!items.some((it) => it.srcWord)) {
    const slot = Math.floor(duration / items.length)
    if (slot >= 1) place(items, 0, slot)
    else dropLines(items)
    return
  }
  let prev: Item | null = null
  let run: Item[] = []
  for (const it of items) {
    if (!it.srcWord) {
      run.push(it)
      continue
    }
    if (run.length > 0) placeRun(run, prev, it)
    run = []
    prev = it
  }
  if (run.length > 0) placeRun(run, prev, null)
}

/**
 * Builds the lyrics the reference text describes: its words and line breaks,
 * Whisper's timings. Returns the new document (always valid), a preview with
 * kept/replaced/inserted/removed words per reference line, statistics and the
 * text that could not be placed. Line bounds are recomputed from the words.
 */
export function alignReference(lyrics: Lyrics, reference: string, makeId: () => string = newId): AlignmentResult {
  const refLines = parseReference(reference)
  const refWords = refLines.flatMap((ws, line) => ws.map((text) => ({ line, text })))
  if (refWords.length === 0) return { ok: false, error: 'В эталонном тексте нет слов' }
  const recognized = lyrics.lines.flatMap((line) => line.words.map((word) => ({ line, word })))
  if (refWords.length > MAX_ALIGN_WORDS || recognized.length > MAX_ALIGN_WORDS) {
    return { ok: false, error: `Текст слишком длинный для сверки (больше ${MAX_ALIGN_WORDS} слов)` }
  }
  const ops = alignSequences(
    recognized.map((r) => normalizeWord(r.word.text)),
    refWords.map((r) => normalizeWord(r.text)),
  )

  const items: Item[] = refWords.map((r) => ({ line: r.line, text: r.text, kind: 'inserted', start: 0, end: 0, estimated: false, dropped: false }))
  const preview: PreviewLine[] = refLines.map(() => ({ words: [], placed: true }))
  const stats: AlignmentStats = { kept: 0, replaced: 0, inserted: 0, removed: 0, unplaced: 0 }
  let lastLine = 0
  for (const op of ops) {
    if (op.kind === 'del') {
      stats.removed++
      preview[lastLine].words.push({ kind: 'removed', old: recognized[op.a].word.text })
      continue
    }
    const item = items[op.b]
    lastLine = item.line
    if (op.kind === 'ins') {
      stats.inserted++
      preview[item.line].words.push({ kind: 'inserted', text: item.text })
      continue
    }
    const src = recognized[op.a]
    item.srcLine = src.line
    item.srcWord = src.word
    item.start = src.word.start_ms
    item.end = src.word.end_ms
    if (op.kind === 'match') {
      item.kind = 'kept'
      stats.kept++
      preview[item.line].words.push({ kind: 'kept', text: item.text })
    } else {
      item.kind = 'replaced'
      stats.replaced++
      preview[item.line].words.push({ kind: 'replaced', text: item.text, old: src.word.text })
    }
  }

  const unplaced: string[] = []
  placeUnpaired(items, refLines, lyrics.duration_ms, unplaced)

  const used = new Set<string>()
  const lines: Line[] = []
  refLines.forEach((_, li) => {
    const own = items.filter((it) => it.line === li && !it.dropped)
    preview[li].placed = own.length > 0
    if (own.length === 0) return
    const counts = new Map<Line, number>()
    for (const it of own) if (it.srcLine) counts.set(it.srcLine, (counts.get(it.srcLine) ?? 0) + 1)
    let source: Line | undefined
    let best = 0
    for (const [line, count] of counts) {
      if (count > best && !used.has(line.id)) {
        source = line
        best = count
      }
    }
    const id = source ? source.id : makeId()
    used.add(id)
    const words: Word[] = own.map((it) => ({ text: it.text, start_ms: it.start, end_ms: it.end, confidence: wordConfidence(it) }))
    const changed = own.filter((it) => it.kind !== 'kept' || it.estimated).map(wordConfidence)
    lines.push({
      id,
      text: words.map((w) => w.text).join(' '),
      start_ms: words[0].start_ms,
      end_ms: words[words.length - 1].end_ms,
      confidence: Math.min(source?.confidence ?? 1, ...changed),
      words,
    })
  })
  stats.unplaced = unplaced.length

  const doc: Lyrics = { ...lyrics, lines }
  const errors = validateLyrics(doc)
  if (errors.length > 0) return { ok: false, error: `Не удалось собрать текст: ${errors[0].path} — ${errors[0].message}` }
  return { ok: true, lyrics: doc, matchRatio: stats.kept / refWords.length, stats, lines: preview, unplaced }
}
