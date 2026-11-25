import { integerError, NumberField } from './fields'
import { noteName } from './gm'
import type { NoteRef, ScoreAction } from './scoreReducer'
import type { Score } from './types'

export interface NoteInspectorProps {
  score: Score
  selection: NoteRef[]
  dispatch(action: ScoreAction): void
}

/** Exact, keyboard-editable fields of the single selected note. */
export function NoteInspector({ score, selection, dispatch }: NoteInspectorProps) {
  const ref = selection.length === 1 ? selection[0] : null
  const note = ref ? score.tracks.find((t) => t.id === ref.trackId)?.notes.find((n) => n.id === ref.noteId) : undefined
  const dur = score.duration_ms

  return (
    <section className="editor-panel" aria-labelledby="note-heading">
      <h2 id="note-heading">Нота</h2>
      {!note || !ref ? (
        <p className="muted">{selection.length > 1 ? `Выбрано нот: ${selection.length}.` : 'Выберите ноту на пианоролле.'}</p>
      ) : (
        <div className="note-fields">
          <NumberField
            label="Высота (0–127)"
            value={note.pitch}
            min={0}
            max={127}
            onCommit={(pitch) => dispatch({ type: 'note/moved', trackId: ref.trackId, noteId: note.id, pitch, startMs: note.start_ms })}
          />
          <p className="muted small" aria-live="polite">
            {noteName(note.pitch)}
          </p>
          <NumberField
            label="Начало, мс"
            value={note.start_ms}
            min={0}
            max={dur - 1}
            onCommit={(startMs) => {
              const err = integerError(startMs, 0, dur - note.duration_ms)
              if (err) return `Нота не помещается: ${err.toLowerCase()}`
              dispatch({ type: 'note/moved', trackId: ref.trackId, noteId: note.id, pitch: note.pitch, startMs })
            }}
          />
          <NumberField
            label="Длительность, мс"
            value={note.duration_ms}
            min={1}
            max={dur}
            onCommit={(durationMs) => {
              const err = integerError(durationMs, 1, dur - note.start_ms)
              if (err) return `Нота не помещается: ${err.toLowerCase()}`
              dispatch({ type: 'note/resized', trackId: ref.trackId, noteId: note.id, durationMs })
            }}
          />
          <NumberField
            label="Громкость ноты (1–127)"
            value={note.velocity}
            min={1}
            max={127}
            onCommit={(velocity) => dispatch({ type: 'note/velocity', trackId: ref.trackId, noteId: note.id, velocity })}
          />
        </div>
      )}
    </section>
  )
}
