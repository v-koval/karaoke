import { NumberField, TextField } from './fields'
import { GM_PROGRAMS } from './gm'
import { DRUM_CHANNEL, type ScoreAction } from './scoreReducer'
import type { Score } from './types'

export interface TrackPanelProps {
  score: Score
  activeTrackId: string
  onActivate(trackId: string): void
  soloed: ReadonlySet<string>
  onToggleSolo(trackId: string): void
  dispatch(action: ScoreAction): void
}

/** Track list with mute/solo, and the active track's name, program and mixer fields. */
export function TrackPanel({ score, activeTrackId, onActivate, soloed, onToggleSolo, dispatch }: TrackPanelProps) {
  const track = score.tracks.find((t) => t.id === activeTrackId)
  const update = (changes: Parameters<typeof updateAction>[1]) => dispatch(updateAction(activeTrackId, changes))

  return (
    <section className="editor-panel track-panel" aria-labelledby="tracks-heading">
      <h2 id="tracks-heading">Дорожки</h2>
      <ul className="track-list">
        {score.tracks.map((t) => (
          <li key={t.id} className={t.id === activeTrackId ? 'active' : undefined}>
            <button type="button" className="track-select" title={t.name} aria-pressed={t.id === activeTrackId} onClick={() => onActivate(t.id)}>
              <span className="track-name">{t.name}</span>
            </button>
            <span className="muted track-kind">{t.kind === 'drums' ? 'ударные' : `кан. ${t.channel + 1}`}</span>
            <label className="check">
              <input
                type="checkbox"
                checked={t.muted}
                aria-label={`Без звука: ${t.name}`}
                onChange={(e) => dispatch(updateAction(t.id, { muted: e.target.checked }))}
              />
              M
            </label>
            <label className="check">
              <input type="checkbox" checked={soloed.has(t.id)} aria-label={`Соло: ${t.name}`} onChange={() => onToggleSolo(t.id)} />S
            </label>
          </li>
        ))}
      </ul>
      {soloed.size > 0 && <p className="muted small">Соло действует только в редакторе и не сохраняется.</p>}
      {track && (
        <div className="track-fields">
          <TextField
            label="Название дорожки"
            value={track.name}
            onCommit={(name) => {
              if (!name.trim()) return 'Название не может быть пустым'
              update({ name })
            }}
          />
          <div className="field">
            <label htmlFor="track-program">{track.kind === 'drums' ? 'Набор ударных (GM program)' : 'Инструмент (GM)'}</label>
            <select id="track-program" value={track.program} onChange={(e) => update({ program: Number(e.target.value) })}>
              {GM_PROGRAMS.map((name, i) => (
                <option key={i} value={i}>
                  {track.kind === 'drums' ? `${i + 1}` : `${i + 1}. ${name}`}
                </option>
              ))}
            </select>
          </div>
          <div className="field">
            <label htmlFor="track-channel">MIDI-канал</label>
            <select id="track-channel" value={track.channel} onChange={(e) => update({ channel: Number(e.target.value) })}>
              {Array.from({ length: 16 }, (_, ch) => (
                <option key={ch} value={ch} disabled={track.kind === 'drums' ? ch !== DRUM_CHANNEL : ch === DRUM_CHANNEL}>
                  {ch === DRUM_CHANNEL ? '10 (ударные)' : String(ch + 1)}
                </option>
              ))}
            </select>
          </div>
          <NumberField label="Громкость дорожки (0–127)" value={track.volume} min={0} max={127} onCommit={(volume) => update({ volume })} />
          <NumberField label="Панорама (0–127)" value={track.pan} min={0} max={127} onCommit={(pan) => update({ pan })} />
        </div>
      )}
    </section>
  )
}

function updateAction(trackId: string, changes: Extract<ScoreAction, { type: 'track/updated' }>['changes']): ScoreAction {
  return { type: 'track/updated', trackId, changes }
}
