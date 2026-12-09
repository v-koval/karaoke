import { useRef, useState, type KeyboardEvent, type PointerEvent } from 'react'
import { isLowConfidence, lyricAt, timingBounds, type LyricsAction, type LyricsResult, type TimingTarget } from './lyricsReducer'
import { useMediaTime } from './mediaClock'
import type { Line, Lyrics } from './types'

export interface LyricsTimelineProps {
  lyrics: Lyrics
  selectedLineId: string | null
  onSelectLine(lineId: string): void
  dispatch(action: LyricsAction): LyricsResult
}

/** Context shown around the selected line in the detail track. */
const PAD_MS = 1000
const KEY_STEP = 10
const KEY_STEP_LARGE = 100

const pct = (ms: number, from: number, span: number) => `${(((ms - from) / span) * 100).toFixed(4).replace(/\.?0+$/, '')}%`

function targetKey(t: TimingTarget) {
  return `${t.lineId}/${t.index ?? 'line'}/${t.edge}`
}

function timingAction(t: TimingTarget, ms: number): LyricsAction {
  const edge = t.edge === 'start' ? { startMs: ms } : { endMs: ms }
  return t.index === undefined ? { type: 'line/timing', lineId: t.lineId, ...edge } : { type: 'word/timing', lineId: t.lineId, index: t.index, ...edge }
}

/**
 * Proportional lyrics timeline: an overview of every line over the song and a
 * detail track of the selected line with draggable start/end handles for the
 * line and each word. Handles are role="slider": pointer drags use pointer
 * capture and commit one edit on release (clamped to the range that keeps the
 * document valid); arrow keys move by 10 ms (Shift: 100 ms), Home/End jump to
 * the limits. Highlighting follows the shared media clock only.
 */
export function LyricsTimeline({ lyrics, selectedLineId, onSelectLine, dispatch }: LyricsTimelineProps) {
  const duration = lyrics.duration_ms
  const selectedIndex = Math.max(0, lyrics.lines.findIndex((l) => l.id === selectedLineId))
  const line: Line | undefined = lyrics.lines[selectedIndex]
  const active = useMediaTime((ms) => {
    const at = lyricAt(lyrics, ms)
    return `${at.line}:${at.word}`
  })
  const [activeLine, activeWord] = active.split(':').map(Number)
  const playhead = useMediaTime((ms) => ms)

  return (
    <div className="lyrics-timeline">
      <div className="timeline-overview" role="group" aria-label="Обзор строк">
        {lyrics.lines.map((l, i) => {
          const low = isLowConfidence(l.confidence)
          return (
            <button
              key={l.id}
              type="button"
              className={`timeline-line${i === selectedIndex ? ' selected' : ''}${i === activeLine ? ' active' : ''}${low ? ' low-confidence' : ''}`}
              style={{ left: pct(l.start_ms, 0, duration), width: pct(l.end_ms, l.start_ms, duration) }}
              aria-label={`Строка ${i + 1}: ${l.words.length > 0 ? l.words.map((w) => w.text).join(' ') : l.text}${low ? ' (низкая уверенность)' : ''}`}
              aria-pressed={i === selectedIndex}
              onClick={() => onSelectLine(l.id)}
            />
          )
        })}
        {playhead !== null && duration > 0 && <span className="timeline-overview-playhead" style={{ left: pct(playhead, 0, duration) }} aria-hidden="true" />}
      </div>
      {line && (
        <Detail
          // Word handles are addressed by position: when the word count changes
          // (delete, merge, or their undo) a drag in progress must not survive
          // and land on whichever word now holds that position.
          key={`${line.id}:${line.words.length}`}
          lyrics={lyrics}
          line={line}
          lineNumber={selectedIndex + 1}
          lineActive={selectedIndex === activeLine}
          activeWord={selectedIndex === activeLine ? activeWord : -1}
          playhead={playhead}
          dispatch={dispatch}
        />
      )}
    </div>
  )
}

function Detail({
  lyrics,
  line,
  lineNumber,
  lineActive,
  activeWord,
  playhead,
  dispatch,
}: {
  lyrics: Lyrics
  line: Line
  lineNumber: number
  lineActive: boolean
  activeWord: number
  playhead: number | null
  dispatch(action: LyricsAction): LyricsResult
}) {
  const trackRef = useRef<HTMLDivElement>(null)
  const from = Math.max(0, line.start_ms - PAD_MS)
  const to = Math.min(lyrics.duration_ms, line.end_ms + PAD_MS)
  const span = Math.max(1, to - from)
  const [drag, setDrag] = useState<{ key: string; pointerId: number; value: number } | null>(null)
  const [message, setMessage] = useState<string | null>(null)

  /** The stored value of a handle. */
  const committed = (t: TimingTarget) => {
    const src = t.index === undefined ? line : line.words[t.index]
    return t.edge === 'start' ? src.start_ms : src.end_ms
  }
  const valueOf = (t: TimingTarget) => (drag?.key === targetKey(t) ? drag.value : committed(t))

  const commit = (t: TimingTarget, ms: number) => {
    const res = dispatch(timingAction(t, ms))
    setMessage(res.error ?? null)
  }

  const handle = (t: TimingTarget, label: string) => {
    const bounds = timingBounds(lyrics, t) ?? { min: 0, max: lyrics.duration_ms }
    const value = valueOf(t)
    const clamp = (ms: number) => Math.min(bounds.max, Math.max(bounds.min, Math.round(ms)))
    const msAt = (clientX: number) => {
      const rect = trackRef.current?.getBoundingClientRect()
      if (!rect || rect.width <= 0) return value
      return from + ((clientX - rect.left) / rect.width) * span
    }
    const onPointerDown = (ev: PointerEvent<HTMLSpanElement>) => {
      if (ev.button !== 0) return
      ev.preventDefault()
      ev.currentTarget.setPointerCapture?.(ev.pointerId)
      ev.currentTarget.focus()
      setDrag({ key: targetKey(t), pointerId: ev.pointerId, value })
    }
    const onPointerMove = (ev: PointerEvent<HTMLSpanElement>) => {
      if (!drag || drag.key !== targetKey(t) || drag.pointerId !== ev.pointerId) return
      setDrag({ ...drag, value: clamp(msAt(ev.clientX)) })
    }
    const end = (ev: PointerEvent<HTMLSpanElement>, keep: boolean) => {
      if (!drag || drag.key !== targetKey(t)) return
      ev.currentTarget.releasePointerCapture?.(drag.pointerId)
      setDrag(null)
      if (keep && drag.value !== committed(t)) commit(t, drag.value)
    }
    const onKeyDown = (ev: KeyboardEvent<HTMLSpanElement>) => {
      let next: number | null = null
      const step = ev.shiftKey ? KEY_STEP_LARGE : KEY_STEP
      if (ev.key === 'ArrowLeft' || ev.key === 'ArrowDown') next = value - step
      else if (ev.key === 'ArrowRight' || ev.key === 'ArrowUp') next = value + step
      else if (ev.key === 'Home') next = bounds.min
      else if (ev.key === 'End') next = bounds.max
      if (next === null) return
      ev.preventDefault()
      const clamped = clamp(next)
      if (clamped !== value) commit(t, clamped)
    }
    return (
      <span
        key={targetKey(t)}
        role="slider"
        tabIndex={0}
        className={`timeline-handle handle-${t.edge}${t.index === undefined ? ' handle-line' : ' handle-word'}${drag?.key === targetKey(t) ? ' dragging' : ''}`}
        style={{ left: pct(value, from, span) }}
        aria-label={label}
        aria-valuemin={bounds.min}
        aria-valuemax={bounds.max}
        aria-valuenow={value}
        aria-valuetext={`${value} мс`}
        onPointerDown={onPointerDown}
        onPointerMove={onPointerMove}
        onPointerUp={(ev) => end(ev, true)}
        onPointerCancel={(ev) => end(ev, false)}
        onKeyDown={onKeyDown}
      />
    )
  }

  const lineStart = valueOf({ lineId: line.id, edge: 'start' })
  const lineEnd = valueOf({ lineId: line.id, edge: 'end' })
  return (
    <div className="timeline-detail" role="group" aria-label={`Тайминг строки ${lineNumber}`}>
      <div className="timeline-scale" aria-hidden="true">
        <span>{(from / 1000).toFixed(1)} с</span>
        <span>{(to / 1000).toFixed(1)} с</span>
      </div>
      <div className="timeline-track" ref={trackRef} data-testid="timeline-track">
        <div
          className={`timeline-line-bar${lineActive ? ' active' : ''}`}
          style={{ left: pct(lineStart, from, span), width: pct(lineEnd, lineStart, span) }}
          aria-hidden="true"
        />
        {line.words.map((w, i) => {
          const s = valueOf({ lineId: line.id, index: i, edge: 'start' })
          const e = valueOf({ lineId: line.id, index: i, edge: 'end' })
          return (
            <div
              key={i}
              data-testid={`timeline-word-${i}`}
              className={`timeline-word${i === activeWord ? ' active' : ''}${isLowConfidence(w.confidence) ? ' low-confidence' : ''}`}
              style={{ left: pct(s, from, span), width: pct(Math.max(e, s), s, span) }}
              title={`${w.text}: ${s}–${e} мс`}
            >
              <span className="timeline-word-text">{w.text}</span>
            </div>
          )
        })}
        {handle({ lineId: line.id, edge: 'start' }, 'Начало строки')}
        {handle({ lineId: line.id, edge: 'end' }, 'Конец строки')}
        {line.words.flatMap((w, i) => [
          handle({ lineId: line.id, index: i, edge: 'start' }, `Начало слова ${i + 1} «${w.text}»`),
          handle({ lineId: line.id, index: i, edge: 'end' }, `Конец слова ${i + 1} «${w.text}»`),
        ])}
        {playhead !== null && playhead >= from && playhead <= to && (
          <span className="timeline-playhead" data-testid="timeline-playhead" style={{ left: pct(playhead, from, span) }} aria-hidden="true" />
        )}
      </div>
      {message && (
        <p className="field-error" role="alert">
          {message}
        </p>
      )}
    </div>
  )
}
