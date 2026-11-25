import { useState, type FormEvent } from 'react'
import { NumberField } from './fields'
import { MAX_BPM, MIN_BPM, type ScoreAction } from './scoreReducer'
import type { Score } from './types'

export interface TempoEditorProps {
  score: Score
  dispatch(action: ScoreAction): void
}

const BPM_ERROR = 'Темп должен быть от 20 до 400 BPM'
const TAKEN = 'На это время уже есть темп'

/**
 * Tempo map in chronological order. The first tempo always starts at 0 ms
 * and cannot be removed, so the map is never empty.
 */
export function TempoEditor({ score, dispatch }: TempoEditorProps) {
  const [time, setTime] = useState('')
  const [bpm, setBpm] = useState('')
  const [error, setError] = useState<string | null>(null)
  const times = new Set(score.tempos.map((t) => t.time_ms))

  const add = (ev: FormEvent) => {
    ev.preventDefault()
    const t = time.trim() === '' ? Number.NaN : Number(time)
    const b = bpm.trim() === '' ? Number.NaN : Number(bpm)
    if (!Number.isInteger(t) || t < 1 || t >= score.duration_ms) return setError(`Время должно быть целым числом от 1 до ${score.duration_ms - 1} мс`)
    if (times.has(t)) return setError(TAKEN)
    if (!(b >= MIN_BPM && b <= MAX_BPM)) return setError(BPM_ERROR)
    setError(null)
    dispatch({ type: 'tempo/added', timeMs: t, bpm: b })
  }

  return (
    <section className="editor-panel" aria-labelledby="tempo-heading">
      <h2 id="tempo-heading">Темп</h2>
      <ol className="tempo-list">
        {score.tempos.map((tempo, i) => (
          <li key={`${i}-${tempo.time_ms}`}>
            <NumberField
              label={`Время темпа ${i + 1}, мс`}
              value={tempo.time_ms}
              min={0}
              max={score.duration_ms - 1}
              disabled={i === 0}
              onCommit={(timeMs) => {
                if (timeMs === 0 || (times.has(timeMs) && timeMs !== tempo.time_ms)) return timeMs === 0 ? 'Темп на 0 мс уже задан' : TAKEN
                dispatch({ type: 'tempo/updated', index: i, timeMs })
              }}
            />
            <NumberField
              label={`BPM темпа ${i + 1}`}
              value={tempo.bpm}
              min={MIN_BPM}
              max={MAX_BPM}
              step={0.01}
              integer={false}
              onCommit={(value) => {
                if (!(value >= MIN_BPM && value <= MAX_BPM)) return BPM_ERROR
                dispatch({ type: 'tempo/updated', index: i, bpm: value })
              }}
            />
            <button
              type="button"
              disabled={i === 0}
              aria-label={`Удалить темп ${i + 1}`}
              title={i === 0 ? 'Первый темп обязателен' : undefined}
              onClick={() => dispatch({ type: 'tempo/removed', index: i })}
            >
              ×
            </button>
          </li>
        ))}
      </ol>
      <form className="tempo-add" onSubmit={add} noValidate>
        <div className="field">
          <label htmlFor="tempo-new-time">Время нового темпа, мс</label>
          <input id="tempo-new-time" type="number" min={1} step={1} inputMode="numeric" value={time} onChange={(e) => setTime(e.target.value)} />
        </div>
        <div className="field">
          <label htmlFor="tempo-new-bpm">BPM нового темпа</label>
          <input id="tempo-new-bpm" type="number" min={MIN_BPM} max={MAX_BPM} step={0.01} inputMode="decimal" value={bpm} onChange={(e) => setBpm(e.target.value)} />
        </div>
        <button type="submit">Добавить темп</button>
        {error && (
          <p className="field-error" role="alert">
            {error}
          </p>
        )}
      </form>
    </section>
  )
}
