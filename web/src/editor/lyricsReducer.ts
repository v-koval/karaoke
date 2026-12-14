import { HISTORY_LIMIT, isUuid, newId, type History, type LocalFieldError } from './scoreReducer'
import { formatTime } from './timeFormat'
import type { Line, Lyrics, Visualizer, Word } from './types'

// Pure lyrics editing state, the counterpart of scoreReducer. Every edit goes
// through applyLyricsAction, which returns a History<Lyrics>: a successful
// edit pushes the previous document to `past` (at most HISTORY_LIMIT entries)
// and clears `future`. An edit that would make the document invalid (timing
// overlap, leaving the duration, words outside their line, non-integer or
// non-finite numbers, unknown line IDs or word positions) or that changes
// nothing returns the very same history object plus a Russian message.
//
// Words have no persistent IDs in schema version 1: a word is addressed by
// its line ID and its position in that line.
//
// A line's text is the join of its words: every word edit rebuilds it, and a
// line left without words is removed. `line/text` stays for lines that have
// no words.

export type LyricsHistory = History<Lyrics>

export type TimingTarget = { lineId: string; edge: 'start' | 'end'; index?: number }

export type LyricsAction =
  | { type: 'lyrics/language'; language: Lyrics['language'] }
  /** Replaces the whole document (reference lyrics applied); one undo step. */
  | { type: 'lyrics/replace'; lyrics: Lyrics }
  | { type: 'line/text'; lineId: string; text: string }
  | { type: 'line/timing'; lineId: string; startMs?: number; endMs?: number }
  /** Splits a line at atMs; the second line gets newId (a new lowercase UUID, see splitLineAction). */
  | { type: 'line/split'; lineId: string; atMs: number; newId: string }
  /** Merges a line with the line that follows it. */
  | { type: 'line/merge'; lineId: string }
  | { type: 'word/text'; lineId: string; index: number; text: string }
  | { type: 'word/timing'; lineId: string; index: number; startMs?: number; endMs?: number }
  /** Joins word `index` with the following word (no space between them). */
  | { type: 'word/merge'; lineId: string; index: number }
  /** Inserts an empty word after word `index`, giving it the second half of that word's time. */
  | { type: 'word/insert'; lineId: string; index: number }
  /** Removes word `index`; removing the line's last word removes the line. */
  | { type: 'word/delete'; lineId: string; index: number }
  /** Removes the line. */
  | { type: 'line/delete'; lineId: string }
  | { type: 'history/undo' }
  | { type: 'history/redo' }
  | { type: 'history/reset'; lyrics: Lyrics }

export interface LyricsResult {
  history: LyricsHistory
  /** True when the document changed (and one undo step was recorded). */
  applied: boolean
  /** Why the edit was refused, in Russian. */
  error?: string
  /** Non-fatal notes about an applied edit (e.g. untimed words on split). */
  warnings: string[]
}

export const LOW_CONFIDENCE = 0.5
export const LANGUAGES = ['ru', 'en'] as const

/** Notice for a removed word (by its button or by clearing its text). */
export const WORD_DELETED = 'Слово удалено — можно отменить'
/** Notice for a removed line. */
export const LINE_DELETED = 'Строка удалена — можно отменить'
/** Notice for a line removed because its last word was removed. */
export const LINE_DELETED_EMPTY = 'Строка удалена — в ней не осталось слов'
/** Notice for reference lyrics applied with lyrics/replace. */
export const REFERENCE_APPLIED = 'Текст сверен с эталоном — можно отменить'

export function isLowConfidence(confidence: number): boolean {
  return !(confidence >= LOW_CONFIDENCE)
}

export function createLyricsHistory(lyrics: Lyrics): LyricsHistory {
  return { past: [], present: lyrics, future: [] }
}

export function splitLineAction(lineId: string, atMs: number, makeId: () => string = newId): LyricsAction {
  return { type: 'line/split', lineId, atMs, newId: makeId().toLowerCase() }
}

export function mergeLinesAction(lineId: string): LyricsAction {
  return { type: 'line/merge', lineId }
}

const isInt = (v: unknown): v is number => typeof v === 'number' && Number.isInteger(v)
const hasNul = (s: string) => s.includes('\u0000')
/** The line text shown for its words; a just-inserted empty word adds nothing. */
const joinWords = (words: readonly Word[]) => words.map((w) => w.text).filter(Boolean).join(' ')

/** A word whose timing cannot be placed: non-integer, empty or inside-out. */
const timed = (w: Word) => isInt(w.start_ms) && isInt(w.end_ms) && w.start_ms < w.end_ms

type Outcome = { lyrics: Lyrics; warnings?: string[] } | { error: string }

function replaceLine(lyrics: Lyrics, index: number, line: Line): Lyrics {
  const lines = lyrics.lines.slice()
  lines[index] = line
  return { ...lyrics, lines }
}

function removeLine(lyrics: Lyrics, index: number): Lyrics {
  const lines = lyrics.lines.slice()
  lines.splice(index, 1)
  return { ...lyrics, lines }
}

/**
 * Stores new words for line li. The line text is always the word join; a line
 * left without words is removed. `notice` is reported when the line stays.
 */
function withWords(lyrics: Lyrics, li: number, words: Word[], notice?: string): Outcome {
  if (words.length === 0) return { lyrics: removeLine(lyrics, li), warnings: [LINE_DELETED_EMPTY] }
  const line = lyrics.lines[li]
  return { lyrics: replaceLine(lyrics, li, { ...line, words, text: joinWords(words) }), warnings: notice ? [notice] : [] }
}

/** Checks the edited line li against its neighbours, the duration and its words. */
function lineTimingError(lyrics: Lyrics, li: number, start: number, end: number): string | null {
  const line = lyrics.lines[li]
  if (!isInt(start) || !isInt(end)) return 'Время должно быть целым числом миллисекунд'
  if (start < 0) return 'Начало не может быть меньше 0:00.000'
  if (start >= end) return 'Конец строки должен быть позже её начала'
  if (end > lyrics.duration_ms) return `Строка выходит за длительность песни (${formatTime(lyrics.duration_ms)})`
  const prev = lyrics.lines[li - 1]
  if (prev && start < prev.end_ms) return `Строка пересекается с предыдущей (она заканчивается в ${formatTime(prev.end_ms)})`
  const next = lyrics.lines[li + 1]
  if (next && end > next.start_ms) return `Строка пересекается со следующей (она начинается в ${formatTime(next.start_ms)})`
  if (line.words.some((w) => w.start_ms < start || w.end_ms > end)) return 'Начало и конец строки должны охватывать все её слова'
  return null
}

function wordTimingError(line: Line, wi: number, start: number, end: number): string | null {
  if (!isInt(start) || !isInt(end)) return 'Время должно быть целым числом миллисекунд'
  if (start >= end) return 'Конец слова должен быть позже его начала'
  if (start < line.start_ms || end > line.end_ms) return `Слово должно оставаться внутри строки (${formatTime(line.start_ms)}–${formatTime(line.end_ms)})`
  const prev = line.words[wi - 1]
  if (prev && start < prev.end_ms) return `Слово пересекается с предыдущим (оно заканчивается в ${formatTime(prev.end_ms)})`
  const next = line.words[wi + 1]
  if (next && end > next.start_ms) return `Слово пересекается со следующим (оно начинается в ${formatTime(next.start_ms)})`
  return null
}

function split(lyrics: Lyrics, li: number, atMs: number, id: string): Outcome {
  const line = lyrics.lines[li]
  if (!isUuid(id) || lyrics.lines.some((l) => l.id === id)) return { error: 'Некорректный идентификатор новой строки' }
  if (!isInt(atMs) || atMs <= line.start_ms || atMs >= line.end_ms) {
    return { error: `Точка разделения должна быть внутри строки (${formatTime(line.start_ms)}–${formatTime(line.end_ms)})` }
  }
  if (line.words.length === 0) return { error: 'В строке нет слов — разделять нечего' }
  // A line with words shows the join of its words, so each half's text is
  // built from its own words (an older diverged text is not visible anyway).
  const left: Word[] = []
  const right: Word[] = []
  let untimed = 0
  line.words.forEach((w) => {
    const placeable = timed(w) && w.start_ms >= line.start_ms && w.end_ms <= line.end_ms
    if (!placeable) {
      untimed++
      left.push(w)
    } else if ((w.start_ms + w.end_ms) / 2 < atMs) {
      left.push(w)
    } else {
      right.push(w)
    }
  })
  // Keep both lines valid: the boundary may not cut a timed word.
  const lastLeftEnd = Math.max(line.start_ms, ...left.filter(timed).map((w) => w.end_ms))
  const firstRightStart = Math.min(line.end_ms, ...right.map((w) => w.start_ms))
  const boundary = Math.min(Math.max(atMs, lastLeftEnd), firstRightStart)
  if (boundary <= line.start_ms || boundary >= line.end_ms) return { error: 'Обе части строки должны иметь ненулевую длительность' }
  const first: Line = { ...line, text: joinWords(left), end_ms: boundary, words: left }
  const second: Line = { id, text: joinWords(right), start_ms: boundary, end_ms: line.end_ms, confidence: line.confidence, words: right }
  const lines = lyrics.lines.slice()
  lines.splice(li, 1, first, second)
  const warnings = untimed
    ? [`${untimed === 1 ? '1 слово' : `${untimed} слов(а)`} без корректного времени оставлено в первой строке — проверьте тайминг`]
    : []
  return { lyrics: { ...lyrics, lines }, warnings }
}

function merge(lyrics: Lyrics, li: number): Outcome {
  const a = lyrics.lines[li]
  const b = lyrics.lines[li + 1]
  if (!b) return { error: 'Это последняя строка — объединять не с чем' }
  const wordless = (l: Line) => l.words.length === 0 && l.text.trim() !== ''
  if ((wordless(a) && b.words.length > 0) || (wordless(b) && a.words.length > 0)) {
    return { error: 'Строку без слов нельзя объединить со строкой со словами — её текст пропал бы. Удалите её или оставьте отдельно' }
  }
  const words = [...a.words, ...b.words]
  const merged: Line = {
    id: a.id,
    // A line with words shows their join; two word-less lines keep their texts.
    text: words.length > 0 ? joinWords(words) : [a.text.trim(), b.text.trim()].filter(Boolean).join(' '),
    start_ms: a.start_ms,
    end_ms: b.end_ms,
    confidence: Math.min(a.confidence, b.confidence),
    words,
  }
  const lines = lyrics.lines.slice()
  lines.splice(li, 2, merged)
  return { lyrics: { ...lyrics, lines } }
}

function apply(lyrics: Lyrics, action: LyricsAction): Outcome {
  if (action.type === 'lyrics/language') {
    return (LANGUAGES as readonly string[]).includes(action.language) ? { lyrics: { ...lyrics, language: action.language } } : { error: 'Язык должен быть ru или en' }
  }
  if (action.type === 'lyrics/replace') {
    if (action.lyrics.duration_ms !== lyrics.duration_ms) return { error: 'Текст не применён: длительность не совпадает с песней' }
    const errors = validateLyrics(action.lyrics)
    if (errors.length > 0) return { error: `Текст не применён: ${errors[0].message}` }
    return { lyrics: action.lyrics, warnings: [REFERENCE_APPLIED] }
  }
  if (!('lineId' in action)) return { error: 'Неизвестное действие' }
  const li = lyrics.lines.findIndex((l) => l.id === action.lineId)
  if (li < 0) return { error: 'Строка не найдена' }
  const line = lyrics.lines[li]
  switch (action.type) {
    case 'line/text':
      if (hasNul(action.text)) return { error: 'Текст не может содержать символ NUL' }
      return { lyrics: replaceLine(lyrics, li, { ...line, text: action.text }) }
    case 'line/timing': {
      const start = action.startMs ?? line.start_ms
      const end = action.endMs ?? line.end_ms
      const err = lineTimingError(lyrics, li, start, end)
      return err ? { error: err } : { lyrics: replaceLine(lyrics, li, { ...line, start_ms: start, end_ms: end }) }
    }
    case 'line/split':
      return split(lyrics, li, action.atMs, action.newId)
    case 'line/merge':
      return merge(lyrics, li)
    case 'word/text': {
      const word = line.words[action.index]
      if (!word || !isInt(action.index)) return { error: 'Слово не найдено' }
      if (hasNul(action.text)) return { error: 'Текст не может содержать символ NUL' }
      const words = line.words.slice()
      if (action.text.trim() === '') {
        words.splice(action.index, 1)
        return withWords(lyrics, li, words, WORD_DELETED)
      }
      words[action.index] = { ...word, text: action.text }
      return withWords(lyrics, li, words)
    }
    case 'word/merge': {
      const a = line.words[action.index]
      if (!a || !isInt(action.index)) return { error: 'Слово не найдено' }
      const b = line.words[action.index + 1]
      if (!b) return { error: 'Это последнее слово строки — объединять не с чем' }
      const words = line.words.slice()
      words.splice(action.index, 2, { ...a, text: a.text + b.text, end_ms: b.end_ms, confidence: Math.min(a.confidence, b.confidence) })
      // Valid words always merge cleanly; inconsistent (e.g. out-of-order or
      // untimed) ones are refused here rather than blocking autosave later.
      const err = wordTimingError({ ...line, words }, action.index, a.start_ms, b.end_ms)
      if (err) return { error: `Слова нельзя объединить: ${err}` }
      return withWords(lyrics, li, words)
    }
    case 'word/insert': {
      const word = line.words[action.index]
      if (!word || !isInt(action.index)) return { error: 'Слово не найдено' }
      if (!timed(word) || word.end_ms - word.start_ms < 2) {
        return { error: 'Слово слишком короткое, чтобы разделить его время с новым словом (нужно не меньше 2 мс)' }
      }
      const mid = word.start_ms + Math.floor((word.end_ms - word.start_ms) / 2)
      const words = line.words.slice()
      words.splice(action.index, 1, { ...word, end_ms: mid }, { text: '', start_ms: mid, end_ms: word.end_ms, confidence: 1 })
      return withWords(lyrics, li, words)
    }
    case 'word/delete': {
      if (!line.words[action.index] || !isInt(action.index)) return { error: 'Слово не найдено' }
      const words = line.words.slice()
      words.splice(action.index, 1)
      return withWords(lyrics, li, words, WORD_DELETED)
    }
    case 'line/delete':
      return { lyrics: removeLine(lyrics, li), warnings: [LINE_DELETED] }
    case 'word/timing': {
      const word = line.words[action.index]
      if (!word || !isInt(action.index)) return { error: 'Слово не найдено' }
      const start = action.startMs ?? word.start_ms
      const end = action.endMs ?? word.end_ms
      const err = wordTimingError(line, action.index, start, end)
      if (err) return { error: err }
      const words = line.words.slice()
      words[action.index] = { ...word, start_ms: start, end_ms: end }
      return { lyrics: replaceLine(lyrics, li, { ...line, words }) }
    }
    default:
      return { error: 'Неизвестное действие' }
  }
}

export function applyLyricsAction(state: LyricsHistory, action: LyricsAction): LyricsResult {
  const unchanged = (error?: string): LyricsResult => ({ history: state, applied: false, error, warnings: [] })
  switch (action.type) {
    case 'history/undo': {
      if (state.past.length === 0) return unchanged()
      const previous = state.past[state.past.length - 1]
      return { history: { past: state.past.slice(0, -1), present: previous, future: [state.present, ...state.future] }, applied: true, warnings: [] }
    }
    case 'history/redo': {
      if (state.future.length === 0) return unchanged()
      const [next, ...future] = state.future
      return { history: { past: [...state.past, state.present].slice(-HISTORY_LIMIT), present: next, future }, applied: true, warnings: [] }
    }
    case 'history/reset':
      return { history: createLyricsHistory(action.lyrics), applied: true, warnings: [] }
    default: {
      const out = apply(state.present, action)
      if ('error' in out) return unchanged(out.error)
      if (JSON.stringify(out.lyrics) === JSON.stringify(state.present)) return unchanged()
      return {
        history: { past: [...state.past, state.present].slice(-HISTORY_LIMIT), present: out.lyrics, future: [] },
        applied: true,
        warnings: out.warnings ?? [],
      }
    }
  }
}

export function lyricsReducer(state: LyricsHistory, action: LyricsAction): LyricsHistory {
  return applyLyricsAction(state, action).history
}

/**
 * The range a timing handle may be dragged to without making the document
 * invalid: neighbours, the line's words (or, for a word, its line) and the
 * song duration. Returns null for an unknown line or word.
 */
export function timingBounds(lyrics: Lyrics, t: TimingTarget): { min: number; max: number } | null {
  const li = lyrics.lines.findIndex((l) => l.id === t.lineId)
  if (li < 0) return null
  const line = lyrics.lines[li]
  if (t.index === undefined) {
    const prev = lyrics.lines[li - 1]
    const next = lyrics.lines[li + 1]
    const first = line.words[0]
    const last = line.words[line.words.length - 1]
    if (t.edge === 'start') return { min: prev ? prev.end_ms : 0, max: Math.min(line.end_ms - 1, first ? first.start_ms : Infinity) }
    return { min: Math.max(line.start_ms + 1, last ? last.end_ms : -Infinity), max: next ? next.start_ms : lyrics.duration_ms }
  }
  const word = line.words[t.index]
  if (!word) return null
  const prev = line.words[t.index - 1]
  const next = line.words[t.index + 1]
  if (t.edge === 'start') return { min: Math.max(line.start_ms, prev ? prev.end_ms : -Infinity), max: word.end_ms - 1 }
  return { min: word.start_ms + 1, max: Math.min(line.end_ms, next ? next.start_ms : Infinity) }
}

/** The line and word playing at ms (start inclusive, end exclusive); -1 when none. */
export function lyricAt(lyrics: Lyrics, ms: number | null): { line: number; word: number } {
  const none = { line: -1, word: -1 }
  if (ms === null || !Number.isFinite(ms)) return none
  const lines = lyrics.lines
  let lo = 0
  let hi = lines.length - 1
  let found = -1
  // Lines are ordered and non-overlapping: binary search the last start <= ms.
  while (lo <= hi) {
    const mid = (lo + hi) >> 1
    if (lines[mid].start_ms <= ms) {
      found = mid
      lo = mid + 1
    } else hi = mid - 1
  }
  if (found < 0 || ms >= lines[found].end_ms) return none
  const word = lines[found].words.findIndex((w) => w.start_ms <= ms && ms < w.end_ms)
  return { line: found, word }
}

/**
 * Mirrors the lyrics schema and the semantic rules of internal/contracts
 * checkLyrics / karaoke_worker.domain.validate_lyrics, so invalid lyrics are
 * never sent. Paths use the server's canonical `$...` form.
 */
export function validateLyrics(lyrics: Lyrics): LocalFieldError[] {
  const errors: LocalFieldError[] = []
  const push = (path: string, message: string) => errors.push({ document: 'lyrics', path, message })
  if (lyrics.schema_version !== 1) push('$.schema_version', 'Версия схемы должна быть 1')
  if (!isInt(lyrics.duration_ms) || lyrics.duration_ms < 1) push('$.duration_ms', 'Длительность должна быть целым числом мс ≥ 1')
  if (!(LANGUAGES as readonly string[]).includes(lyrics.language)) push('$.language', 'Язык должен быть ru или en')
  const ids = new Set<string>()
  let previousEnd = 0
  lyrics.lines.forEach((line, li) => {
    const at = `$.lines[${li}]`
    if (!isUuid(line.id)) push(`${at}.id`, 'Идентификатор строки должен быть UUID в нижнем регистре')
    else if (ids.has(line.id)) push(`${at}.id`, 'Повторяющийся идентификатор строки')
    ids.add(line.id)
    if (hasNul(line.text)) push(`${at}.text`, 'Текст не может содержать символ NUL')
    if (!(line.confidence >= 0 && line.confidence <= 1)) push(`${at}.confidence`, 'Уверенность должна быть числом от 0 до 1')
    const { start_ms: start, end_ms: end } = line
    if (!isInt(start) || start < 0) push(`${at}.start_ms`, 'Начало строки должно быть целым числом мс ≥ 0')
    if (!isInt(end) || end < 1) push(`${at}.end_ms`, 'Конец строки должен быть целым числом мс ≥ 1')
    if (!(start < end) || end > lyrics.duration_ms) push(`${at}.end_ms`, 'Строка должна заканчиваться после начала и не позже конца песни')
    else if (start < previousEnd) push(`${at}.start_ms`, 'Строка пересекается с предыдущей')
    if (start < end) previousEnd = Math.max(previousEnd, end)
    let previousWordEnd = start
    line.words.forEach((w, wi) => {
      const wat = `${at}.words[${wi}]`
      if (hasNul(w.text)) push(`${wat}.text`, 'Текст не может содержать символ NUL')
      if (!(w.confidence >= 0 && w.confidence <= 1)) push(`${wat}.confidence`, 'Уверенность должна быть числом от 0 до 1')
      if (!isInt(w.start_ms) || w.start_ms < 0) push(`${wat}.start_ms`, 'Начало слова должно быть целым числом мс ≥ 0')
      if (!isInt(w.end_ms) || w.end_ms < 1) push(`${wat}.end_ms`, 'Конец слова должен быть целым числом мс ≥ 1')
      if (!(w.start_ms < w.end_ms)) push(`${wat}.end_ms`, 'Конец слова должен быть позже его начала')
      else if (w.start_ms < start) push(`${wat}.start_ms`, 'Слово начинается раньше строки')
      else if (w.end_ms > end) push(`${wat}.end_ms`, 'Слово заканчивается позже строки')
      else if (w.start_ms < previousWordEnd) push(`${wat}.start_ms`, 'Слово пересекается с предыдущим')
      if (w.start_ms < w.end_ms) previousWordEnd = Math.max(previousWordEnd, w.end_ms)
    })
  })
  return errors
}

export const COLOR_RE = /^#[0-9A-Fa-f]{6}$/

/** Mirrors contracts/visualizer.schema.json. */
export function validateVisualizer(v: Visualizer): LocalFieldError[] {
  const errors: LocalFieldError[] = []
  const push = (path: string, message: string) => errors.push({ document: 'visualizer', path, message })
  if (v.schema_version !== 1) push('$.schema_version', 'Версия схемы должна быть 1')
  if (v.theme !== 'dark' && v.theme !== 'light') push('$.theme', 'Тема должна быть dark или light')
  if (typeof v.background !== 'string' || !COLOR_RE.test(v.background)) push('$.background', 'Цвет фона должен быть в формате #RRGGBB')
  if (typeof v.foreground !== 'string' || !COLOR_RE.test(v.foreground)) push('$.foreground', 'Цвет текста должен быть в формате #RRGGBB')
  if (typeof v.show_wave !== 'boolean') push('$.show_wave', 'Показ волны должен быть да или нет')
  if (v.cover_asset !== undefined && !isUuid(v.cover_asset)) push('$.cover_asset', 'Обложка должна быть UUID ассета в нижнем регистре')
  if (v.cover_style !== undefined && v.cover_style !== 'image' && v.cover_style !== 'overlay') push('$.cover_style', 'Стиль обложки должен быть image или overlay')
  return errors
}
