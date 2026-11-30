import { describe, expect, it, vi } from 'vitest'
import {
  addNoteAction,
  beatLengthAt,
  beatTimes,
  copyNotesAction,
  createHistory,
  HISTORY_LIMIT,
  newId,
  scoreReducer,
  validateScore,
  type ScoreHistory,
} from './scoreReducer'
import { BASS, D1, DRUMS, makeScore, N1, N2, NEW1, NEW2 } from './testFixtures'
import type { Score } from './types'

const initial = () => createHistory(makeScore())
const bass = (h: ScoreHistory) => h.present.tracks[0]
const note = (h: ScoreHistory, id = N1) => bass(h).notes.find((n) => n.id === id)!

const INTEGRAL_SCORE_JSON = '{"schema_version":1.0,"duration_ms":4000.0,"ppq":480.0,"tempos":[{"time_ms":0.0,"bpm":120.0}],' +
  '"tracks":[{"id":"d0f43cf6-fb6c-4f17-b5fd-366084c2a502","name":"Bass","kind":"pitched","channel":1.0,"program":33.0,' +
  '"volume":100.0,"pan":64.0,"muted":false,"notes":[' +
  '{"id":"8b2c7048-23ef-45aa-9767-efabf17fbf55","pitch":48.0,"start_ms":0.0,"duration_ms":1.0,"velocity":90.0},' +
  '{"id":"1b8f7c3e-2f4a-4d61-9a7e-4c2d8b1f6e93","pitch":48.0,"start_ms":1.0,"duration_ms":1.0,"velocity":90.0}]}]}'

describe('scoreReducer notes', () => {
  it('moves a note and supports undo', () => {
    const start = initial()
    const moved = scoreReducer(start, { type: 'note/moved', trackId: BASS, noteId: N1, pitch: 45, startMs: 500 })
    expect(moved.present.tracks[0].notes[0]).toMatchObject({ pitch: 45, start_ms: 500, duration_ms: 500 })
    expect(scoreReducer(moved, { type: 'history/undo' }).present).toEqual(makeScore())
  })

  it('adds a note with the given lowercase UUID', () => {
    const next = scoreReducer(initial(), {
      type: 'note/added', trackId: BASS, note: { id: NEW1, pitch: 60, start_ms: 2000, duration_ms: 400, velocity: 100 },
    })
    expect(bass(next).notes).toHaveLength(3)
    expect(note(next, NEW1)).toEqual({ id: NEW1, pitch: 60, start_ms: 2000, duration_ms: 400, velocity: 100 })
  })

  it('creates add-note actions with crypto.randomUUID ids', () => {
    const spy = vi.spyOn(crypto, 'randomUUID').mockReturnValue(NEW1.toUpperCase() as `${string}-${string}-${string}-${string}-${string}`)
    const action = addNoteAction(BASS, { pitch: 60, startMs: 0, durationMs: 100, velocity: 90 })
    expect(spy).toHaveBeenCalled()
    expect(action).toEqual({ type: 'note/added', trackId: BASS, note: { id: NEW1, pitch: 60, start_ms: 0, duration_ms: 100, velocity: 90 } })
    expect(newId()).toBe(NEW1)
  })

  it('rejects duplicate or malformed note ids', () => {
    const start = initial()
    for (const id of [N1, 'not-a-uuid', NEW1.toUpperCase()]) {
      const next = scoreReducer(start, { type: 'note/added', trackId: BASS, note: { id, pitch: 60, start_ms: 0, duration_ms: 10, velocity: 90 } })
      expect(next).toBe(start)
    }
  })

  it('resizes a note and clamps its end to the score duration', () => {
    const next = scoreReducer(initial(), { type: 'note/resized', trackId: BASS, noteId: N2, durationMs: 99999 })
    expect(note(next, N2)).toMatchObject({ start_ms: 1000, duration_ms: 3000 })
    const tiny = scoreReducer(initial(), { type: 'note/resized', trackId: BASS, noteId: N2, durationMs: -5 })
    expect(note(tiny, N2).duration_ms).toBe(1)
  })

  it('clamps pitch, start and keeps duration when moving past the end', () => {
    const next = scoreReducer(initial(), { type: 'note/moved', trackId: BASS, noteId: N1, pitch: 300, startMs: 3900 })
    expect(note(next)).toMatchObject({ pitch: 127, start_ms: 3500, duration_ms: 500 })
    const low = scoreReducer(initial(), { type: 'note/moved', trackId: BASS, noteId: N1, pitch: -4, startMs: -100 })
    expect(note(low)).toMatchObject({ pitch: 0, start_ms: 0 })
  })

  it('rounds fractional values to integers', () => {
    const next = scoreReducer(initial(), { type: 'note/moved', trackId: BASS, noteId: N1, pitch: 45.6, startMs: 10.4 })
    expect(note(next)).toMatchObject({ pitch: 46, start_ms: 10 })
  })

  it('copies notes with new ids and an offset', () => {
    const ids = [NEW1, NEW2]
    expect(copyNotesAction([{ trackId: BASS, noteId: N1 }, { trackId: BASS, noteId: N2 }], 1000, () => ids.shift()!)).toEqual({
      type: 'notes/copied', offsetMs: 1000,
      notes: [{ trackId: BASS, noteId: N1, newId: NEW1 }, { trackId: BASS, noteId: N2, newId: NEW2 }],
    })
    const ok = scoreReducer(initial(), {
      type: 'notes/copied', offsetMs: 1000,
      notes: [{ trackId: BASS, noteId: N1, newId: NEW1 }, { trackId: BASS, noteId: N2, newId: NEW2 }],
    })
    expect(note(ok, NEW1)).toEqual({ id: NEW1, pitch: 48, start_ms: 1000, duration_ms: 500, velocity: 90 })
    expect(note(ok, NEW2)).toEqual({ id: NEW2, pitch: 50, start_ms: 2000, duration_ms: 250, velocity: 80 })
    expect(bass(ok).notes).toHaveLength(4)
  })

  it('rejects copies that reuse a new id', () => {
    const start = initial()
    const next = scoreReducer(start, {
      type: 'notes/copied', offsetMs: 1000,
      notes: [{ trackId: BASS, noteId: N1, newId: NEW1 }, { trackId: BASS, noteId: N2, newId: NEW1 }],
    })
    expect(next).toBe(start)
  })

  it('deletes notes across tracks in one undo step', () => {
    const next = scoreReducer(initial(), { type: 'notes/deleted', notes: [{ trackId: BASS, noteId: N1 }, { trackId: DRUMS, noteId: D1 }] })
    expect(bass(next).notes.map((n) => n.id)).toEqual([N2])
    expect(next.present.tracks[1].notes).toEqual([])
    expect(scoreReducer(next, { type: 'history/undo' }).present).toEqual(makeScore())
  })

  it('edits and clamps velocity', () => {
    expect(note(scoreReducer(initial(), { type: 'note/velocity', trackId: BASS, noteId: N1, velocity: 0 })).velocity).toBe(1)
    expect(note(scoreReducer(initial(), { type: 'note/velocity', trackId: BASS, noteId: N1, velocity: 500 })).velocity).toBe(127)
    expect(note(scoreReducer(initial(), { type: 'note/velocity', trackId: BASS, noteId: N1, velocity: 64 })).velocity).toBe(64)
  })

  it('ignores unknown ids and non-finite numbers without touching history', () => {
    const start = initial()
    expect(scoreReducer(start, { type: 'note/moved', trackId: BASS, noteId: NEW1, pitch: 1, startMs: 1 })).toBe(start)
    expect(scoreReducer(start, { type: 'note/moved', trackId: NEW1, noteId: N1, pitch: 1, startMs: 1 })).toBe(start)
    expect(scoreReducer(start, { type: 'note/moved', trackId: BASS, noteId: N1, pitch: Number.NaN, startMs: 1 })).toBe(start)
    expect(scoreReducer(start, { type: 'note/velocity', trackId: BASS, noteId: N1, velocity: Number.POSITIVE_INFINITY })).toBe(start)
    expect(scoreReducer(start, { type: 'notes/deleted', notes: [] })).toBe(start)
    // @ts-expect-error unknown action
    expect(scoreReducer(start, { type: 'bogus' })).toBe(start)
  })

  it('does not record no-op edits', () => {
    const start = initial()
    expect(scoreReducer(start, { type: 'note/velocity', trackId: BASS, noteId: N1, velocity: 90 })).toBe(start)
  })
})

describe('scoreReducer quantize', () => {
  it('snaps starts to the nearest beat and preserves duration', () => {
    let h = scoreReducer(initial(), { type: 'note/moved', trackId: BASS, noteId: N1, pitch: 48, startMs: 740 })
    h = scoreReducer(h, { type: 'note/moved', trackId: BASS, noteId: N2, pitch: 50, startMs: 1260 })
    const q = scoreReducer(h, { type: 'notes/quantized', notes: [{ trackId: BASS, noteId: N1 }, { trackId: BASS, noteId: N2 }] })
    expect(note(q)).toMatchObject({ start_ms: 500, duration_ms: 500 })
    expect(note(q, N2)).toMatchObject({ start_ms: 1500, duration_ms: 250 })
  })

  it('uses the tempo map', () => {
    let h = scoreReducer(initial(), { type: 'tempo/added', timeMs: 1000, bpm: 60 })
    h = scoreReducer(h, { type: 'note/moved', trackId: BASS, noteId: N2, pitch: 50, startMs: 2400 })
    const q = scoreReducer(h, { type: 'notes/quantized', notes: [{ trackId: BASS, noteId: N2 }] })
    expect(note(q, N2).start_ms).toBe(2000)
  })

  it('keeps quantized notes inside the score', () => {
    const h = scoreReducer(initial(), { type: 'note/moved', trackId: BASS, noteId: N1, pitch: 48, startMs: 3400 })
    const q = scoreReducer(h, { type: 'notes/quantized', notes: [{ trackId: BASS, noteId: N1 }] })
    expect(note(q)).toMatchObject({ start_ms: 3500, duration_ms: 500 })
  })

  it('reports the beat length in effect at a time', () => {
    const s = makeScore()
    s.tempos = [{ time_ms: 0, bpm: 120 }, { time_ms: 1000, bpm: 90 }]
    expect(beatLengthAt(s, 999)).toBe(500)
    expect(beatLengthAt(s, 1000)).toBe(667)
  })

  it('lists beat times per tempo segment', () => {
    const s = makeScore()
    s.duration_ms = 3000
    s.tempos = [{ time_ms: 0, bpm: 120 }, { time_ms: 1250, bpm: 60 }]
    expect(beatTimes(s)).toEqual([0, 500, 1000, 1250, 2250, 3000])
  })
})

describe('scoreReducer tracks', () => {
  it('updates name, program, volume, pan and mute', () => {
    const next = scoreReducer(initial(), { type: 'track/updated', trackId: BASS, changes: { name: ' Бас ', program: 34, volume: 90, pan: 10, muted: true } })
    expect(bass(next)).toMatchObject({ name: 'Бас', program: 34, volume: 90, pan: 10, muted: true })
  })

  it('clamps program, volume and pan', () => {
    const next = scoreReducer(initial(), { type: 'track/updated', trackId: BASS, changes: { program: 200, volume: -1, pan: 128 } })
    expect(bass(next)).toMatchObject({ program: 127, volume: 0, pan: 127 })
  })

  it('rejects empty names', () => {
    const start = initial()
    expect(scoreReducer(start, { type: 'track/updated', trackId: BASS, changes: { name: '   ' } })).toBe(start)
  })

  it('enforces drum channel rules', () => {
    const start = initial()
    expect(scoreReducer(start, { type: 'track/updated', trackId: BASS, changes: { channel: 9 } })).toBe(start)
    expect(scoreReducer(start, { type: 'track/updated', trackId: DRUMS, changes: { channel: 2 } })).toBe(start)
    expect(scoreReducer(start, { type: 'track/updated', trackId: BASS, changes: { channel: 16 } })).toBe(start)
    expect(bass(scoreReducer(start, { type: 'track/updated', trackId: BASS, changes: { channel: 3 } })).channel).toBe(3)
  })
})

describe('scoreReducer tempos', () => {
  it('adds tempos in chronological order', () => {
    let h = scoreReducer(initial(), { type: 'tempo/added', timeMs: 2000, bpm: 90 })
    h = scoreReducer(h, { type: 'tempo/added', timeMs: 1000, bpm: 100 })
    expect(h.present.tempos).toEqual([{ time_ms: 0, bpm: 120 }, { time_ms: 1000, bpm: 100 }, { time_ms: 2000, bpm: 90 }])
  })

  it('updates a tempo and re-sorts', () => {
    let h = scoreReducer(initial(), { type: 'tempo/added', timeMs: 1000, bpm: 100 })
    h = scoreReducer(h, { type: 'tempo/added', timeMs: 2000, bpm: 90 })
    h = scoreReducer(h, { type: 'tempo/updated', index: 2, timeMs: 500, bpm: 95.5 })
    expect(h.present.tempos).toEqual([{ time_ms: 0, bpm: 120 }, { time_ms: 500, bpm: 95.5 }, { time_ms: 1000, bpm: 100 }])
  })

  it('rejects invalid tempo edits', () => {
    const start = scoreReducer(initial(), { type: 'tempo/added', timeMs: 1000, bpm: 100 })
    const cases = [
      { type: 'tempo/added', timeMs: 1000, bpm: 90 },
      { type: 'tempo/added', timeMs: 1500, bpm: 19 },
      { type: 'tempo/added', timeMs: 1500, bpm: 401 },
      { type: 'tempo/added', timeMs: -1, bpm: 100 },
      { type: 'tempo/updated', index: 0, timeMs: 10 },
      { type: 'tempo/updated', index: 1, timeMs: 0 },
      { type: 'tempo/updated', index: 5, bpm: 100 },
      { type: 'tempo/removed', index: 0 },
    ] as const
    for (const action of cases) expect(scoreReducer(start, action)).toBe(start)
  })

  it('removes a tempo but keeps at least one', () => {
    const start = initial()
    expect(scoreReducer(start, { type: 'tempo/removed', index: 0 })).toBe(start)
    const h = scoreReducer(scoreReducer(start, { type: 'tempo/added', timeMs: 1000, bpm: 100 }), { type: 'tempo/removed', index: 1 })
    expect(h.present.tempos).toEqual([{ time_ms: 0, bpm: 120 }])
  })
})

describe('history', () => {
  it('redoes an undone edit and a new edit clears the future', () => {
    const a = scoreReducer(initial(), { type: 'note/velocity', trackId: BASS, noteId: N1, velocity: 10 })
    const undone = scoreReducer(a, { type: 'history/undo' })
    expect(undone.future).toHaveLength(1)
    expect(note(scoreReducer(undone, { type: 'history/redo' })).velocity).toBe(10)
    const b = scoreReducer(undone, { type: 'note/velocity', trackId: BASS, noteId: N1, velocity: 20 })
    expect(b.future).toEqual([])
    expect(scoreReducer(b, { type: 'history/redo' })).toBe(b)
  })

  it('ignores undo and redo at the ends', () => {
    const start = initial()
    expect(scoreReducer(start, { type: 'history/undo' })).toBe(start)
    expect(scoreReducer(start, { type: 'history/redo' })).toBe(start)
  })

  it('keeps at most 100 past entries', () => {
    let h = initial()
    for (let v = 1; v <= 120; v++) h = scoreReducer(h, { type: 'note/velocity', trackId: BASS, noteId: N1, velocity: v })
    expect(HISTORY_LIMIT).toBe(100)
    expect(h.past).toHaveLength(100)
    expect(h.past[0].tracks[0].notes[0].velocity).toBe(20)
  })

  it('resets to a loaded score', () => {
    const a = scoreReducer(initial(), { type: 'note/velocity', trackId: BASS, noteId: N1, velocity: 10 })
    const reset = scoreReducer(a, { type: 'history/reset', score: makeScore() })
    expect(reset).toEqual(createHistory(makeScore()))
  })

  it('never mutates previous states', () => {
    const start = initial()
    const frozen = JSON.stringify(start)
    scoreReducer(start, { type: 'note/moved', trackId: BASS, noteId: N1, pitch: 60, startMs: 100 })
    scoreReducer(start, { type: 'notes/deleted', notes: [{ trackId: BASS, noteId: N2 }] })
    scoreReducer(start, { type: 'tempo/added', timeMs: 100, bpm: 100 })
    expect(JSON.stringify(start)).toBe(frozen)
  })
})

describe('validateScore', () => {
  const duplicateChannelMessage = 'Несколько включённых дорожек не могут использовать один MIDI-канал'
  const overlapMessage = 'Ноты одной высоты не должны пересекаться после преобразования в MIDI-тики'

  it('accepts the fixture', () => {
    expect(validateScore(makeScore())).toEqual([])
  })

  it('accepts integral-valued raw JSON numbers without mutating the score', () => {
    const score = JSON.parse(INTEGRAL_SCORE_JSON) as Score
    const before = structuredClone(score)
    expect(validateScore(score)).toEqual([])
    expect(score).toEqual(before)
  })

  it('keeps exact tick collision parity for integral-valued raw JSON numbers', () => {
    const raw = INTEGRAL_SCORE_JSON.replace('"bpm":120.0', '"bpm":20.7')
      .replace('"start_ms":0.0', '"start_ms":624.0')
      .replace('"start_ms":1.0', '"start_ms":625.0')
    expect(validateScore(JSON.parse(raw) as Score)).toContainEqual({
      document: 'score', path: '$.tracks[0].notes[1].start_ms', message: overlapMessage,
    })
  })

  it('reports canonical paths for nonintegral, nonfinite, and boolean note times', () => {
    const cases = [
      { field: 'start_ms', value: 1.5, path: '$.tracks[0].notes[0].start_ms' },
      { field: 'start_ms', value: Number.NaN, path: '$.tracks[0].notes[0].start_ms' },
      { field: 'start_ms', value: true, path: '$.tracks[0].notes[0].start_ms' },
      { field: 'duration_ms', value: 1.5, path: '$.tracks[0].notes[0].duration_ms' },
      { field: 'duration_ms', value: Number.POSITIVE_INFINITY, path: '$.tracks[0].notes[0].duration_ms' },
      { field: 'pitch', value: 48.5, path: '$.tracks[0].notes[0].pitch' },
      { field: 'pitch', value: Number.NaN, path: '$.tracks[0].notes[0].pitch' },
      { field: 'pitch', value: true, path: '$.tracks[0].notes[0].pitch' },
      { field: 'velocity', value: 90.5, path: '$.tracks[0].notes[0].velocity' },
      { field: 'velocity', value: Number.POSITIVE_INFINITY, path: '$.tracks[0].notes[0].velocity' },
      { field: 'velocity', value: true, path: '$.tracks[0].notes[0].velocity' },
    ] as const
    for (const tc of cases) {
      const score = JSON.parse(INTEGRAL_SCORE_JSON) as Score
      score.tracks[0].notes[0][tc.field] = tc.value as number
      expect(validateScore(score)).toContainEqual(expect.objectContaining({ document: 'score', path: tc.path }))
    }
    const score = JSON.parse(INTEGRAL_SCORE_JSON) as Score
    score.duration_ms = 4000.5
    expect(validateScore(score)).toContainEqual(expect.objectContaining({ document: 'score', path: '$.duration_ms' }))
    score.duration_ms = 0
    expect(validateScore(score)).toContainEqual(expect.objectContaining({ document: 'score', path: '$.duration_ms' }))
  })

  it('keeps pitch and velocity inside their schema ranges', () => {
    for (const tc of [
      { field: 'pitch', value: -1, path: '$.tracks[0].notes[0].pitch' },
      { field: 'pitch', value: 128, path: '$.tracks[0].notes[0].pitch' },
      { field: 'velocity', value: 0, path: '$.tracks[0].notes[0].velocity' },
      { field: 'velocity', value: 128, path: '$.tracks[0].notes[0].velocity' },
    ] as const) {
      const score = JSON.parse(INTEGRAL_SCORE_JSON) as Score
      score.tracks[0].notes[0][tc.field] = tc.value
      expect(validateScore(score)).toContainEqual(expect.objectContaining({ document: 'score', path: tc.path }))
    }
  })

  it('returns a duration field error instead of throwing for unsafe note-end arithmetic', () => {
    for (const [start, duration] of [
      [Number.MAX_VALUE, Number.MAX_VALUE],
      [Number.MAX_SAFE_INTEGER, 2],
    ]) {
      const score = JSON.parse(INTEGRAL_SCORE_JSON) as Score
      score.tracks[0].notes[0].start_ms = start
      score.tracks[0].notes[0].duration_ms = duration
      let errors: ReturnType<typeof validateScore>
      expect(() => { errors = validateScore(score) }).not.toThrow()
      expect(errors!).toContainEqual(expect.objectContaining({ document: 'score', path: '$.tracks[0].notes[0].duration_ms' }))
    }
  })

  it('reports Russian messages for invalid documents', () => {
    const s = makeScore()
    s.tempos = [{ time_ms: 10, bpm: 10 }]
    s.tracks[0].channel = 9
    s.tracks[0].notes[0].start_ms = 3900
    const messages = validateScore(s).map((e) => e.message)
    expect(messages).toEqual(expect.arrayContaining([
      'Первый темп должен начинаться с 0 мс',
      'Темп должен быть от 20 до 400 BPM',
      'Канал 10 зарезервирован для ударных',
      'Нота выходит за длительность партитуры',
    ]))
  })

  it('reports a duplicate channel when a matching track is unmuted', () => {
    const s = makeScore()
    s.tracks[1] = { ...s.tracks[1], kind: 'pitched', channel: 1, muted: true }
    const next = scoreReducer(createHistory(s), { type: 'track/updated', trackId: DRUMS, changes: { muted: false } })
    expect(validateScore(next.present)).toContainEqual({ document: 'score', path: '$.tracks[1].channel', message: duplicateChannelMessage })
  })

  it('reports same-pitch notes that collide only after exact PPQ480 conversion', () => {
    const s = makeScore()
    s.tempos = [{ time_ms: 0, bpm: 20.7 }]
    s.tracks = [{ ...s.tracks[0], notes: [
      { ...s.tracks[0].notes[0], start_ms: 624, duration_ms: 1 },
      { ...s.tracks[0].notes[1], pitch: 48, start_ms: 625, duration_ms: 1 },
    ] }]
    expect(validateScore(s)).toContainEqual({ document: 'score', path: '$.tracks[0].notes[1].start_ms', message: overlapMessage })

    s.tempos = [{ time_ms: 0, bpm: 120 }, { time_ms: 100, bpm: 20.7 }]
    s.tracks[0].notes[0].start_ms = 124
    s.tracks[0].notes[1].start_ms = 125
    expect(validateScore(s)).toContainEqual({ document: 'score', path: '$.tracks[0].notes[1].start_ms', message: overlapMessage })
  })

  it.each([
    {
      name: 'add',
      edit: () => scoreReducer(initial(), {
        type: 'note/added' as const, trackId: BASS,
        note: { id: NEW1, pitch: 48, start_ms: 100, duration_ms: 100, velocity: 90 },
      }),
      path: '$.tracks[0].notes[2].start_ms',
    },
    {
      name: 'copy',
      edit: () => scoreReducer(initial(), {
        type: 'notes/copied' as const, offsetMs: 0, notes: [{ trackId: BASS, noteId: N1, newId: NEW1 }],
      }),
      path: '$.tracks[0].notes[2].start_ms',
    },
    {
      name: 'move',
      edit: () => scoreReducer(initial(), { type: 'note/moved' as const, trackId: BASS, noteId: N2, pitch: 48, startMs: 400 }),
      path: '$.tracks[0].notes[1].start_ms',
    },
    {
      name: 'resize',
      edit: () => {
        const moved = scoreReducer(initial(), { type: 'note/moved', trackId: BASS, noteId: N2, pitch: 48, startMs: 1000 })
        return scoreReducer(moved, { type: 'note/resized', trackId: BASS, noteId: N1, durationMs: 1500 })
      },
      path: '$.tracks[0].notes[1].start_ms',
    },
  ])('reports an overlap created by a $name operation', ({ edit, path }) => {
    expect(validateScore(edit().present)).toContainEqual({ document: 'score', path, message: overlapMessage })
  })

  it('reports an overlap created by quantizing a note onto another onset', () => {
    let next = scoreReducer(initial(), { type: 'note/resized', trackId: BASS, noteId: N1, durationMs: 1 })
    next = scoreReducer(next, { type: 'note/moved', trackId: BASS, noteId: N2, pitch: 48, startMs: 100 })
    expect(validateScore(next.present)).toEqual([])
    next = scoreReducer(next, { type: 'notes/quantized', notes: [{ trackId: BASS, noteId: N2 }] })
    expect(note(next, N2).start_ms).toBe(0)
    expect(validateScore(next.present)).toContainEqual({ document: 'score', path: '$.tracks[0].notes[1].start_ms', message: overlapMessage })
  })

  it('accepts touching notes, different pitches, and muted conflicts', () => {
    const s = makeScore()
    s.tempos = [{ time_ms: 0, bpm: 20.7 }]
    s.tracks = [
      { ...s.tracks[0], notes: [
        { ...s.tracks[0].notes[0], start_ms: 0, duration_ms: 500 },
        { ...s.tracks[0].notes[1], pitch: 48, start_ms: 500, duration_ms: 500 },
        { id: NEW1, pitch: 49, start_ms: 0, duration_ms: 500, velocity: 90 },
      ] },
      { ...s.tracks[1], kind: 'pitched', channel: 1, muted: true, notes: [
        { ...s.tracks[1].notes[0], pitch: 60, start_ms: 624, duration_ms: 1 },
        { id: NEW2, pitch: 60, start_ms: 625, duration_ms: 1, velocity: 90 },
      ] },
    ]
    expect(validateScore(s)).toEqual([])
  })
})

describe('newId outside a secure context', () => {
  it('generates a lowercase v4 UUID when crypto.randomUUID is unavailable (plain-HTTP LAN deployments)', async () => {
    const { newId } = await import('./scoreReducer')
    const original = crypto.randomUUID
    Object.defineProperty(crypto, 'randomUUID', { configurable: true, value: undefined })
    try {
      const ids = new Set(Array.from({ length: 50 }, () => newId()))
      expect(ids.size).toBe(50)
      for (const id of ids) expect(id).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/)
    } finally {
      Object.defineProperty(crypto, 'randomUUID', { configurable: true, value: original })
    }
  })
})
