import type { Note, Score, Tempo, Track } from './types'

// Pure score editing state. Every edit goes through scoreReducer, which
// returns a History<Score>: a successful edit pushes the previous score to
// `past` (at most HISTORY_LIMIT entries) and clears `future`. An action that
// is invalid (unknown IDs, non-finite numbers, schema violations that cannot
// be clamped) or changes nothing returns the very same state object, so
// callers can detect a rejected edit with `===` and history is never polluted.
//
// Numeric note fields are clamped instead of rejected: pitch 0–127, velocity
// 1–127, duration ≥ 1 ms, start ≥ 0 and note end ≤ score duration (moving or
// quantizing a note keeps its duration and shifts it back inside the score).
// Track solo is ephemeral editor state and deliberately not part of a Score.

export const HISTORY_LIMIT = 100

export interface History<T> {
  past: T[]
  present: T
  future: T[]
}

export type ScoreHistory = History<Score>

export interface NoteRef {
  trackId: string
  noteId: string
}

export type TrackChanges = Partial<Pick<Track, 'name' | 'program' | 'volume' | 'pan' | 'channel' | 'muted'>>

/** All edits the score editor can make. */
export type ScoreAction =
  /** Adds a note; its id must be a new lowercase UUID (see addNoteAction). */
  | { type: 'note/added'; trackId: string; note: Note }
  /** Moves a note to a pitch and start time, keeping its duration. */
  | { type: 'note/moved'; trackId: string; noteId: string; pitch: number; startMs: number }
  | { type: 'note/resized'; trackId: string; noteId: string; durationMs: number }
  | { type: 'note/velocity'; trackId: string; noteId: string; velocity: number }
  /** Duplicates notes in their tracks, shifted by offsetMs, with the given new ids. */
  | { type: 'notes/copied'; notes: (NoteRef & { newId: string })[]; offsetMs: number }
  | { type: 'notes/deleted'; notes: NoteRef[] }
  /** Snaps note starts to the nearest beat of the tempo map, keeping durations. */
  | { type: 'notes/quantized'; notes: NoteRef[] }
  | { type: 'track/updated'; trackId: string; changes: TrackChanges }
  | { type: 'tempo/added'; timeMs: number; bpm: number }
  | { type: 'tempo/updated'; index: number; timeMs?: number; bpm?: number }
  | { type: 'tempo/removed'; index: number }
  | { type: 'history/undo' }
  | { type: 'history/redo' }
  /** Replaces the score (a freshly loaded revision) and clears history. */
  | { type: 'history/reset'; score: Score }

export const MIN_BPM = 20
export const MAX_BPM = 400
export const DRUM_CHANNEL = 9

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/

export function isUuid(value: string): boolean {
  return UUID.test(value)
}

/**
 * A new lowercase v4 UUID. crypto.randomUUID exists only in secure contexts
 * (HTTPS or localhost); a venue serving the UI over plain HTTP on the LAN
 * gets the same format from crypto.getRandomValues.
 */
export function newId(): string {
  if (typeof crypto.randomUUID === 'function') return crypto.randomUUID().toLowerCase()
  const b = crypto.getRandomValues(new Uint8Array(16))
  b[6] = (b[6] & 0x0f) | 0x40
  b[8] = (b[8] & 0x3f) | 0x80
  const h = Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('')
  return `${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20)}`
}

export function addNoteAction(
  trackId: string,
  note: { pitch: number; startMs: number; durationMs: number; velocity: number },
  makeId: () => string = newId,
): ScoreAction {
  return {
    type: 'note/added',
    trackId,
    note: { id: makeId(), pitch: note.pitch, start_ms: note.startMs, duration_ms: note.durationMs, velocity: note.velocity },
  }
}

export function copyNotesAction(notes: NoteRef[], offsetMs: number, makeId: () => string = newId): ScoreAction {
  return { type: 'notes/copied', offsetMs, notes: notes.map((n) => ({ ...n, newId: makeId() })) }
}

export function createHistory(score: Score): ScoreHistory {
  return { past: [], present: score, future: [] }
}

const clamp = (v: number, lo: number, hi: number) => Math.min(hi, Math.max(lo, v))
const finite = (...values: number[]) => values.every((v) => Number.isFinite(v))
const int = (v: number) => Math.round(v)

/** Places a note of `duration` starting near `start` inside [0, scoreMs]. */
function fit(start: number, duration: number, scoreMs: number): { start_ms: number; duration_ms: number } {
  const duration_ms = clamp(int(duration), 1, scoreMs)
  return { start_ms: clamp(int(start), 0, scoreMs - duration_ms), duration_ms }
}

function mapNote(score: Score, trackId: string, noteId: string, f: (n: Note) => Note | null): Score | null {
  const ti = score.tracks.findIndex((t) => t.id === trackId)
  if (ti < 0) return null
  const ni = score.tracks[ti].notes.findIndex((n) => n.id === noteId)
  if (ni < 0) return null
  const updated = f(score.tracks[ti].notes[ni])
  if (!updated) return null
  const notes = score.tracks[ti].notes.slice()
  notes[ni] = updated
  const tracks = score.tracks.slice()
  tracks[ti] = { ...tracks[ti], notes }
  return { ...score, tracks }
}

function allNoteIds(score: Score): Set<string> {
  return new Set(score.tracks.flatMap((t) => t.notes.map((n) => n.id)))
}

function findNote(score: Score, ref: NoteRef): Note | undefined {
  return score.tracks.find((t) => t.id === ref.trackId)?.notes.find((n) => n.id === ref.noteId)
}

/**
 * Beat start times (ms) of the tempo map within [0, duration_ms]: each tempo
 * event starts a new beat grid at its own time; the score end is included.
 */
export function beatTimes(score: Score): number[] {
  const out: number[] = []
  const tempos = score.tempos
  for (let i = 0; i < tempos.length; i++) {
    const from = tempos[i].time_ms
    const to = Math.min(i + 1 < tempos.length ? tempos[i + 1].time_ms : score.duration_ms, score.duration_ms)
    const beat = 60000 / tempos[i].bpm
    for (let k = 0; from + k * beat < to; k++) out.push(Math.round(from + k * beat))
  }
  if (out[out.length - 1] !== score.duration_ms) out.push(score.duration_ms)
  return out
}

/** Length of one beat (ms, rounded) under the tempo in effect at `ms`. */
export function beatLengthAt(score: Score, ms: number): number {
  let bpm = score.tempos[0]?.bpm ?? 120
  for (const t of score.tempos) if (t.time_ms <= ms) bpm = t.bpm
  return Math.round(60000 / bpm)
}

function nearest(times: number[], t: number): number {
  let best = times[0]
  for (const v of times) if (Math.abs(v - t) < Math.abs(best - t)) best = v
  return best
}

function tempoInvalid(tempos: Tempo[]): boolean {
  if (tempos.length === 0 || tempos[0].time_ms !== 0) return true
  return tempos.some((t, i) =>
    !finite(t.time_ms, t.bpm) || !Number.isInteger(t.time_ms) || t.time_ms < 0 || t.bpm < MIN_BPM || t.bpm > MAX_BPM ||
    (i > 0 && t.time_ms <= tempos[i - 1].time_ms))
}

function sortTempos(tempos: Tempo[]): Tempo[] {
  return tempos.slice().sort((a, b) => a.time_ms - b.time_ms)
}

function channelAllowed(kind: Track['kind'], channel: number): boolean {
  if (!Number.isInteger(channel) || channel < 0 || channel > 15) return false
  return kind === 'drums' ? channel === DRUM_CHANNEL : channel !== DRUM_CHANNEL
}

function updateTrack(track: Track, changes: TrackChanges): Track | null {
  const next = { ...track }
  if (changes.name !== undefined) {
    const name = changes.name.trim()
    if (!name) return null
    next.name = name
  }
  for (const key of ['program', 'volume', 'pan'] as const) {
    const v = changes[key]
    if (v === undefined) continue
    if (!finite(v)) return null
    next[key] = clamp(int(v), 0, 127)
  }
  if (changes.channel !== undefined) {
    if (!channelAllowed(track.kind, changes.channel)) return null
    next.channel = changes.channel
  }
  if (changes.muted !== undefined) next.muted = changes.muted
  return next
}

/** Applies an edit to a score; null means invalid. */
function apply(score: Score, action: ScoreAction): Score | null {
  const dur = score.duration_ms
  switch (action.type) {
    case 'note/added': {
      const n = action.note
      if (!isUuid(n.id) || allNoteIds(score).has(n.id)) return null
      if (!finite(n.pitch, n.start_ms, n.duration_ms, n.velocity)) return null
      const ti = score.tracks.findIndex((t) => t.id === action.trackId)
      if (ti < 0) return null
      const start_ms = clamp(int(n.start_ms), 0, dur - 1)
      const note: Note = {
        id: n.id,
        pitch: clamp(int(n.pitch), 0, 127),
        start_ms,
        duration_ms: clamp(int(n.duration_ms), 1, dur - start_ms),
        velocity: clamp(int(n.velocity), 1, 127),
      }
      const tracks = score.tracks.slice()
      tracks[ti] = { ...tracks[ti], notes: [...tracks[ti].notes, note] }
      return { ...score, tracks }
    }
    case 'note/moved':
      if (!finite(action.pitch, action.startMs)) return null
      return mapNote(score, action.trackId, action.noteId, (n) => ({
        ...n,
        pitch: clamp(int(action.pitch), 0, 127),
        ...fit(action.startMs, n.duration_ms, dur),
      }))
    case 'note/resized':
      if (!finite(action.durationMs)) return null
      return mapNote(score, action.trackId, action.noteId, (n) => ({
        ...n,
        duration_ms: clamp(int(action.durationMs), 1, dur - n.start_ms),
      }))
    case 'note/velocity':
      if (!finite(action.velocity)) return null
      return mapNote(score, action.trackId, action.noteId, (n) => ({ ...n, velocity: clamp(int(action.velocity), 1, 127) }))
    case 'notes/copied': {
      if (action.notes.length === 0 || !finite(action.offsetMs)) return null
      const ids = allNoteIds(score)
      let next = score
      for (const ref of action.notes) {
        const src = findNote(score, ref)
        if (!src || !isUuid(ref.newId) || ids.has(ref.newId)) return null
        ids.add(ref.newId)
        const ti = next.tracks.findIndex((t) => t.id === ref.trackId)
        const copy: Note = { ...src, id: ref.newId, ...fit(src.start_ms + action.offsetMs, src.duration_ms, dur) }
        const tracks = next.tracks.slice()
        tracks[ti] = { ...tracks[ti], notes: [...tracks[ti].notes, copy] }
        next = { ...next, tracks }
      }
      return next
    }
    case 'notes/deleted': {
      if (action.notes.length === 0 || action.notes.some((r) => !findNote(score, r))) return null
      const drop = new Set(action.notes.map((r) => `${r.trackId}/${r.noteId}`))
      return {
        ...score,
        tracks: score.tracks.map((t) =>
          t.notes.some((n) => drop.has(`${t.id}/${n.id}`)) ? { ...t, notes: t.notes.filter((n) => !drop.has(`${t.id}/${n.id}`)) } : t),
      }
    }
    case 'notes/quantized': {
      if (action.notes.length === 0) return null
      const beats = beatTimes(score)
      let next: Score | null = score
      for (const ref of action.notes) {
        next = next && mapNote(next, ref.trackId, ref.noteId, (n) => ({ ...n, ...fit(nearest(beats, n.start_ms), n.duration_ms, dur) }))
      }
      return next
    }
    case 'track/updated': {
      const ti = score.tracks.findIndex((t) => t.id === action.trackId)
      if (ti < 0) return null
      const track = updateTrack(score.tracks[ti], action.changes)
      if (!track) return null
      const tracks = score.tracks.slice()
      tracks[ti] = track
      return { ...score, tracks }
    }
    case 'tempo/added': {
      const tempos = sortTempos([...score.tempos, { time_ms: action.timeMs, bpm: action.bpm }])
      return tempoInvalid(tempos) ? null : { ...score, tempos }
    }
    case 'tempo/updated': {
      const old = score.tempos[action.index]
      if (!old) return null
      const updated = { time_ms: action.timeMs ?? old.time_ms, bpm: action.bpm ?? old.bpm }
      const tempos = sortTempos(score.tempos.map((t, i) => (i === action.index ? updated : t)))
      return tempoInvalid(tempos) ? null : { ...score, tempos }
    }
    case 'tempo/removed': {
      if (action.index <= 0 || action.index >= score.tempos.length) return null
      return { ...score, tempos: score.tempos.filter((_, i) => i !== action.index) }
    }
    default:
      return null
  }
}

export function scoreReducer(state: ScoreHistory, action: ScoreAction): ScoreHistory {
  switch (action.type) {
    case 'history/undo': {
      if (state.past.length === 0) return state
      const previous = state.past[state.past.length - 1]
      return { past: state.past.slice(0, -1), present: previous, future: [state.present, ...state.future] }
    }
    case 'history/redo': {
      if (state.future.length === 0) return state
      const [next, ...future] = state.future
      return { past: [...state.past, state.present].slice(-HISTORY_LIMIT), present: next, future }
    }
    case 'history/reset':
      return createHistory(action.score)
    default: {
      const next = apply(state.present, action)
      if (!next || JSON.stringify(next) === JSON.stringify(state.present)) return state
      return { past: [...state.past, state.present].slice(-HISTORY_LIMIT), present: next, future: [] }
    }
  }
}

export interface LocalFieldError {
  document: 'score' | 'lyrics' | 'visualizer'
  path: string
  message: string
}

interface Rational {
  numerator: bigint
  denominator: bigint
}

interface MidiTempo {
  timeMs: number
  rate: Rational
  startTick: bigint
}

interface MidiInterval {
  start: bigint
  end: bigint
  index: number
}

const MIDI_PPQ = 480n

/** The exact rational value of a JavaScript binary64 number. */
function binaryFloat(value: number): Rational {
  const bits = new DataView(new ArrayBuffer(8))
  bits.setFloat64(0, value)
  const raw = bits.getBigUint64(0)
  const exponent = Number((raw >> 52n) & 0x7ffn)
  const fraction = raw & 0xfffffffffffffn
  const negative = (raw >> 63n) !== 0n
  const mantissa = exponent === 0 ? fraction : (1n << 52n) | fraction
  const shift = (exponent === 0 ? -1074 : exponent - 1075)
  let numerator = mantissa
  let denominator = 1n
  if (shift >= 0) numerator <<= BigInt(shift)
  else denominator <<= BigInt(-shift)
  return { numerator: negative ? -numerator : numerator, denominator }
}

function scale(value: Rational, numerator: bigint, denominator: bigint): Rational {
  return { numerator: value.numerator * numerator, denominator: value.denominator * denominator }
}

function multiply(a: Rational, b: Rational): Rational {
  return { numerator: a.numerator * b.numerator, denominator: a.denominator * b.denominator }
}

function add(a: Rational, b: Rational): Rational {
  return {
    numerator: a.numerator * b.denominator + b.numerator * a.denominator,
    denominator: a.denominator * b.denominator,
  }
}

function roundMidiTick(value: Rational): bigint {
  let quotient = value.numerator / value.denominator
  const remainder = value.numerator % value.denominator
  if (remainder * 2n >= value.denominator) quotient++
  return quotient
}

function midiTempos(tempos: Tempo[]): MidiTempo[] {
  const out: MidiTempo[] = []
  for (const [index, tempo] of tempos.entries()) {
    const rate = scale(binaryFloat(tempo.bpm), MIDI_PPQ, 60000n)
    let startTick = 0n
    if (index > 0) {
      const previous = out[index - 1]
      const elapsed = { numerator: BigInt(tempo.time_ms - previous.timeMs), denominator: 1n }
      startTick = roundMidiTick(add({ numerator: previous.startTick, denominator: 1n }, multiply(previous.rate, elapsed)))
    }
    out.push({ timeMs: tempo.time_ms, rate, startTick })
  }
  return out
}

function msToMidiTick(ms: number, tempos: MidiTempo[]): bigint {
  let index = 0
  for (let i = 1; i < tempos.length && tempos[i].timeMs <= ms; i++) index = i
  const tempo = tempos[index]
  const elapsed = { numerator: BigInt(ms - tempo.timeMs), denominator: 1n }
  return roundMidiTick(add({ numerator: tempo.startTick, denominator: 1n }, multiply(tempo.rate, elapsed)))
}

function noteMidiInterval(note: Note, index: number, tempos: MidiTempo[]): MidiInterval {
  const start = msToMidiTick(note.start_ms, tempos)
  const convertedEnd = msToMidiTick(note.start_ms + note.duration_ms, tempos)
  return { start, end: convertedEnd > start ? convertedEnd : start + 1n, index }
}

/**
 * Checks the rules a save would be refused for (schema ranges and the
 * semantic rules of internal/contracts) and reports them in Russian, so an
 * invalid score is never sent. The server remains authoritative.
 */
export function validateScore(score: Score): LocalFieldError[] {
  const errors: LocalFieldError[] = []
  const push = (path: string, message: string) => errors.push({ document: 'score', path, message })
  if (!Number.isInteger(score.duration_ms)) push('$.duration_ms', 'Длительность партитуры должна быть целым числом мс')
  if (score.duration_ms < 1) push('$.duration_ms', 'Длительность партитуры должна быть не меньше 1 мс')
  if (score.tempos.length === 0) push('$.tempos', 'Нужен хотя бы один темп')
  score.tempos.forEach((t, i) => {
    if (i === 0 && t.time_ms !== 0) push('$.tempos[0].time_ms', 'Первый темп должен начинаться с 0 мс')
    if (!Number.isInteger(t.time_ms) || t.time_ms < 0) push(`$.tempos[${i}].time_ms`, 'Время темпа должно быть целым числом мс ≥ 0')
    if (i > 0 && t.time_ms <= score.tempos[i - 1].time_ms) push(`$.tempos[${i}].time_ms`, 'Темпы должны идти строго по возрастанию времени')
    if (!(t.bpm >= MIN_BPM && t.bpm <= MAX_BPM)) push(`$.tempos[${i}].bpm`, 'Темп должен быть от 20 до 400 BPM')
  })
  const ids = new Set<string>()
  const channels = new Set<number>()
  const convertedTempos = tempoInvalid(score.tempos) ? [] : midiTempos(score.tempos)
  score.tracks.forEach((track, ti) => {
    const at = `$.tracks[${ti}]`
    if (!track.name.trim()) push(`${at}.name`, 'Название дорожки не может быть пустым')
    if (!channelAllowed(track.kind, track.channel)) {
      push(`${at}.channel`, track.kind === 'drums' ? 'Ударные должны быть на канале 10' : 'Канал 10 зарезервирован для ударных')
    }
    if (!track.muted) {
      if (channels.has(track.channel)) push(`${at}.channel`, 'Несколько включённых дорожек не могут использовать один MIDI-канал')
      channels.add(track.channel)
    }
    const pitches = new Map<number, MidiInterval[]>()
    track.notes.forEach((n, ni) => {
      const np = `${at}.notes[${ni}]`
      if (ids.has(n.id)) push(`${np}.id`, 'Повторяющийся идентификатор ноты')
      ids.add(n.id)
      if (!Number.isInteger(n.pitch)) push(`${np}.pitch`, 'Высота ноты должна быть целым числом')
      if (n.pitch < 0 || n.pitch > 127) push(`${np}.pitch`, 'Высота ноты должна быть от 0 до 127')
      if (!Number.isInteger(n.velocity)) push(`${np}.velocity`, 'Громкость ноты должна быть целым числом')
      if (n.velocity < 1 || n.velocity > 127) push(`${np}.velocity`, 'Громкость ноты должна быть от 1 до 127')
      if (!Number.isInteger(n.start_ms)) push(`${np}.start_ms`, 'Начало ноты должно быть целым числом мс')
      if (!Number.isInteger(n.duration_ms)) push(`${np}.duration_ms`, 'Длительность ноты должна быть целым числом мс')
      if (n.duration_ms < 1) push(`${np}.duration_ms`, 'Длительность ноты должна быть не меньше 1 мс')
      const noteEnd = n.start_ms + n.duration_ms
      if (!Number.isSafeInteger(noteEnd)) push(`${np}.duration_ms`, 'Конец ноты должен быть конечным безопасным целым числом мс')
      if (n.start_ms < 0 || noteEnd > score.duration_ms) push(`${np}.start_ms`, 'Нота выходит за длительность партитуры')
      if (!track.muted && convertedTempos.length > 0 && Number.isInteger(n.start_ms) && n.start_ms >= 0 &&
          Number.isInteger(n.duration_ms) && n.duration_ms >= 1 && Number.isSafeInteger(noteEnd)) {
        const intervals = pitches.get(n.pitch) ?? []
        intervals.push(noteMidiInterval(n, ni, convertedTempos))
        pitches.set(n.pitch, intervals)
      }
    })
    for (const intervals of pitches.values()) {
      intervals.sort((a, b) => a.start < b.start ? -1 : a.start > b.start ? 1 : a.end < b.end ? -1 : a.end > b.end ? 1 : 0)
      let previousEnd = -1n
      for (const interval of intervals) {
        if (interval.start < previousEnd) {
          push(`${at}.notes[${interval.index}].start_ms`, 'Ноты одной высоты не должны пересекаться после преобразования в MIDI-тики')
        }
        if (interval.end > previousEnd) previousEnd = interval.end
      }
    }
  })
  return errors
}
