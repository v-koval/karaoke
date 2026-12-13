import { useState, type FormEvent } from 'react'
import { NumberField, TIME_FORMAT_ERROR, TimeField } from './fields'
import { MAX_BPM, MIN_BPM, type ScoreAction } from './scoreReducer'
import { formatTime, parseTime } from './timeFormat'
import type { Score } from './types'

export interface TempoEditorProps {
  score: Score
  dispatch(action: ScoreAction): void
}

const BPM_ERROR = 'Темп должен быть от 20 до 400 BPM'
const TAKEN = 'На это время уже есть темп'

/**
 * Tempo map as a compact table in chronological order. Times are shown and
 * typed as m:ss.mmm. The first tempo always starts at 0 ms and cannot be
 * changed or removed, so the map is never empty.
 */
export function TempoEditor({ score, dispatch }: TempoEditorProps) {
  const [time, setTime] = useState('')
  const [bpm, setBpm] = useState('')
  const [error, setError] = useState<string | null>(null)
  const times = new Set(score.tempos.map((t) => t.time_ms))
  const last = score.duration_ms - 1
  const rangeError = `Время должно быть от 0:00.001 до ${formatTime(last)}`

  const add = (ev: FormEvent) => {
    ev.preventDefault()
    const t = parseTime(time)
    const b = bpm.trim() === '' ? Number.NaN : Number(bpm)
    if (t === null) return setError(TIME_FORMAT_ERROR)
    if (t < 1 || t > last) return setError(rangeError)
    if (times.has(t)) return setError(TAKEN)
    if (!(b >= MIN_BPM && b <= MAX_BPM)) return setError(BPM_ERROR)
    setError(null)
    setTime('')
    setBpm('')
    dispatch({ type: 'tempo/added', timeMs: t, bpm: b })
  }

  return (
    <section className="editor-panel tempo-panel" aria-labelledby="tempo-heading">
      <h2 id="tempo-heading">Темп</h2>
      <form onSubmit={add} noValidate>
        <div className="tempo-scroll">
          <table className="tempo-table" aria-labelledby="tempo-heading">
            <thead>
              <tr>
                <th scope="col" className="tempo-num">
                  №
                </th>
                <th scope="col">Начало</th>
                <th scope="col">BPM</th>
                <th scope="col" className="tempo-act">
                  <span className="visually-hidden">Действия</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {score.tempos.map((tempo, i) => (
                <tr key={`${i}-${tempo.time_ms}`}>
                  <td className="tempo-num muted">{i + 1}</td>
                  <td>
                    <TimeField
                      label={`Время темпа ${i + 1}`}
                      hideLabel
                      value={tempo.time_ms}
                      disabled={i === 0}
                      onCommit={(timeMs) => {
                        if (timeMs === 0) return 'Темп на 0:00.000 уже задан'
                        if (timeMs > last) return rangeError
                        if (times.has(timeMs) && timeMs !== tempo.time_ms) return TAKEN
                        dispatch({ type: 'tempo/updated', index: i, timeMs })
                      }}
                    />
                  </td>
                  <td>
                    <NumberField
                      label={`BPM темпа ${i + 1}`}
                      hideLabel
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
                  </td>
                  <td className="tempo-act">
                    <button
                      type="button"
                      className="icon-button"
                      disabled={i === 0}
                      aria-label={`Удалить темп ${i + 1}`}
                      title={i === 0 ? 'Первый темп обязателен' : 'Удалить темп'}
                      onClick={() => dispatch({ type: 'tempo/removed', index: i })}
                    >
                      ×
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        <div className="tempo-add">
          <span className="tempo-num muted" aria-hidden="true">
            +
          </span>
          <div className="field">
            <label htmlFor="tempo-new-time" className="visually-hidden">
              Время нового темпа
            </label>
            <input
              id="tempo-new-time"
              type="text"
              inputMode="decimal"
              autoComplete="off"
              placeholder="м:сс.ммм"
              value={time}
              onChange={(e) => setTime(e.target.value)}
            />
          </div>
          <div className="field">
            <label htmlFor="tempo-new-bpm" className="visually-hidden">
              BPM нового темпа
            </label>
            <input
              id="tempo-new-bpm"
              type="number"
              min={MIN_BPM}
              max={MAX_BPM}
              step={0.01}
              inputMode="decimal"
              placeholder="BPM"
              value={bpm}
              onChange={(e) => setBpm(e.target.value)}
            />
          </div>
          <button type="submit">Добавить темп</button>
        </div>
        {error && (
          <p className="field-error" role="alert">
            {error}
          </p>
        )}
      </form>
    </section>
  )
}
