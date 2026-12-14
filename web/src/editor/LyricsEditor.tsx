import { memo, useEffect, useRef, useState, type ButtonHTMLAttributes } from 'react'
import { TextField, TimeField } from './fields'
import {
  isLowConfidence,
  LANGUAGES,
  lyricAt,
  mergeLinesAction,
  splitLineAction,
  type LyricsAction,
  type LyricsResult,
} from './lyricsReducer'
import { useMediaTime } from './mediaClock'
import { formatTime } from './timeFormat'
import type { Line, Lyrics } from './types'

export interface LyricsEditorProps {
  lyrics: Lyrics
  canUndo: boolean
  canRedo: boolean
  dispatch(action: LyricsAction): LyricsResult
  /** The line whose words are open (also shown in the timeline). */
  selectedLineId: string | null
  onSelectLine(lineId: string): void
}

const LANGUAGE_NAMES: Record<Lyrics['language'], string> = { ru: 'Русский', en: 'English' }

/**
 * Keyboard-first lyrics editor: controlled line/word text fields and numeric
 * start/end fields (the accessible alternative to timeline handles). A value
 * the reducer refuses stays in its field with the reason and is not applied.
 * Lines and words with confidence below 0.5 are marked in text, not by colour
 * alone; the line playing at the shared media time is highlighted.
 * A line's text is read-only and built from its words (editable only for a
 * line without words). Words can be added after a word (sharing its time in
 * half), merged with the next one or deleted; a word left empty is deleted,
 * and lines can be deleted.
 */
/**
 * Memoized: the editor page re-renders on every score edit, and the lyrics
 * list (kept mounted in a hidden tab) only needs to follow lyrics changes.
 */
export const LyricsEditor = memo(function LyricsEditor({ lyrics, canUndo, canRedo, dispatch, selectedLineId, onSelectLine }: LyricsEditorProps) {
  const [notice, setNotice] = useState<string | null>(null)
  const activeLine = useMediaTime((ms) => lyricAt(lyrics, ms).line)
  const rootRef = useRef<HTMLDivElement>(null)
  const undoRef = useRef<HTMLButtonElement>(null)
  const pendingFocus = useRef<FocusTarget | null>(null)

  // Delete and merge remount the rows that held focus (the pressed button or
  // the cleared field); move focus to the nearest surviving control instead
  // of letting it fall back to the page.
  useEffect(() => {
    const target = pendingFocus.current
    pendingFocus.current = null
    const root = rootRef.current
    if (!target || !root) return
    const current = document.activeElement
    if (current && current !== document.body && current.isConnected) return
    if (target.lineId !== undefined && target.wordIndex !== undefined) {
      const rows = root.querySelectorAll(`[data-line-id="${target.lineId}"] [data-word-row]`)
      const row = rows[Math.min(target.wordIndex, rows.length - 1)]
      const input = row?.querySelector('input')
      if (input) return input.focus()
    }
    const toggles = root.querySelectorAll<HTMLButtonElement>('[data-words-toggle]')
    const toggle = toggles[Math.min(target.lineIndex, toggles.length - 1)]
    if (toggle) return toggle.focus()
    undoRef.current?.focus()
  }, [lyrics])

  /** Remembers where focus goes if an applied action removes the focused row. */
  const rememberFocus = (action: LyricsAction) => {
    if (!('lineId' in action)) return
    const lineIndex = lyrics.lines.findIndex((l) => l.id === action.lineId)
    if (lineIndex < 0) return
    if (action.type === 'line/delete') pendingFocus.current = { lineIndex }
    else if (action.type === 'word/insert') pendingFocus.current = { lineIndex, lineId: action.lineId, wordIndex: action.index + 1 }
    else if (action.type === 'word/delete' || action.type === 'word/merge' || (action.type === 'word/text' && action.text.trim() === '')) {
      pendingFocus.current = { lineIndex, lineId: action.lineId, wordIndex: action.index }
    }
  }

  /** Dispatches and returns the refusal reason for the field that asked. */
  const run = (action: LyricsAction): string | null => {
    rememberFocus(action)
    const res = dispatch(action)
    if (!res.applied) pendingFocus.current = null
    if (res.applied) setNotice(res.warnings.length ? res.warnings.join(' ') : null)
    return res.error ?? null
  }
  /** Dispatches from a button; a refusal is shown in the message area. */
  const act = (action: LyricsAction) => {
    rememberFocus(action)
    const res = dispatch(action)
    if (!res.applied) pendingFocus.current = null
    setNotice(res.error ?? (res.warnings.length ? res.warnings.join(' ') : null))
  }

  return (
    <div className="lyrics-editor" ref={rootRef}>
      <div className="lyrics-toolbar" role="toolbar" aria-label="Правка текста">
        <button ref={undoRef} type="button" onClick={() => act({ type: 'history/undo' })} disabled={!canUndo}>
          Отменить правку текста
        </button>
        <button type="button" onClick={() => act({ type: 'history/redo' })} disabled={!canRedo}>
          Повторить правку текста
        </button>
        <label className="inline-field">
          Язык текста
          <select value={lyrics.language} onChange={(e) => act({ type: 'lyrics/language', language: e.target.value as Lyrics['language'] })}>
            {LANGUAGES.map((l) => (
              <option key={l} value={l}>
                {LANGUAGE_NAMES[l]}
              </option>
            ))}
          </select>
        </label>
      </div>
      <p className="lyrics-notice" role="status" aria-live="polite" aria-label="Сообщения редактора текста">
        {notice}
      </p>
      {lyrics.lines.length === 0 ? (
        <p className="muted">В тексте нет строк.</p>
      ) : (
        <>
          <div className="lyrics-grid-head lyrics-line-grid" aria-hidden="true">
            <span>№</span>
            <span>Текст</span>
            <span>Начало</span>
            <span>Конец</span>
            <span />
          </div>
          <ol className="lyrics-lines">
          {lyrics.lines.map((line, i) => (
            <LineRow
              key={line.id}
              line={line}
              number={i + 1}
              isLast={i === lyrics.lines.length - 1}
              duration={lyrics.duration_ms}
              active={i === activeLine}
              open={line.id === selectedLineId}
              onToggle={() => onSelectLine(line.id)}
              run={run}
              act={act}
            />
          ))}
          </ol>
        </>
      )}
    </div>
  )
})

/** Where focus goes after a delete or merge: the word at wordIndex, else the line's place. */
type FocusTarget = { lineIndex: number; lineId?: string; wordIndex?: number }

function LowConfidence() {
  return <span className="confidence-flag">низкая уверенность</span>
}

type IconButtonProps = { label: string; icon: string; onClick(): void } & Omit<ButtonHTMLAttributes<HTMLButtonElement>, 'onClick' | 'type'>

/** A square icon button whose full name is both its accessible name and its tooltip. */
function IconButton({ label, icon, onClick, className, ...rest }: IconButtonProps) {
  return (
    <button type="button" className={`icon-button${className ? ` ${className}` : ''}`} aria-label={label} title={label} onClick={onClick} {...rest}>
      <span aria-hidden="true">{icon}</span>
    </button>
  )
}

/** Keeps a missing button's place so the action columns stay aligned. */
function Gap() {
  return <span className="icon-gap" aria-hidden="true" />
}

const READONLY_HINT = 'Меняется через слова строки'

/** Refuses a time past the end of the song before it reaches the reducer. */
function withinSong(duration: number, ms: number, apply: () => string | null): string | null {
  return ms > duration ? `Время должно быть не позже ${formatTime(duration)}` : apply()
}

function LineRow({
  line,
  number,
  isLast,
  duration,
  active,
  open,
  onToggle,
  run,
  act,
}: {
  line: Line
  number: number
  isLast: boolean
  duration: number
  active: boolean
  open: boolean
  onToggle(): void
  run(action: LyricsAction): string | null
  act(action: LyricsAction): void
}) {
  const low = isLowConfidence(line.confidence)
  const wordsId = `words-${line.id}`
  const percent = Math.round(line.confidence * 100)
  return (
    <li
      className={`lyrics-line${active ? ' active' : ''}${low ? ' low-confidence' : ''}${open ? ' open' : ''}`}
      aria-label={`Строка ${number}`}
      aria-current={active ? 'true' : undefined}
      data-line-id={line.id}
    >
      <div className="lyrics-line-grid">
        <div className="line-meta">
          <span className="line-number">{number}</span>
          <span className={`confidence${low ? ' low' : ''}`} title={`Уверенность распознавания ${percent}%`}>
            <span className="visually-hidden">уверенность </span>
            {percent}%
          </span>
          {low && (
            <span className="visually-hidden">
              <LowConfidence />
            </span>
          )}
        </div>
        {line.words.length === 0 ? (
          <TextField
            className="line-text"
            hideLabel
            label={`Текст строки ${number}`}
            value={line.text}
            onCommit={(text) => run({ type: 'line/text', lineId: line.id, text })}
          />
        ) : (
          <div className="field line-text">
            <label htmlFor={`line-text-${line.id}`} className="visually-hidden">
              Текст строки {number}
            </label>
            <input
              id={`line-text-${line.id}`}
              type="text"
              className="line-text-readonly"
              readOnly
              title={READONLY_HINT}
              value={line.words.map((w) => w.text).join(' ')}
              aria-describedby={`line-text-hint-${line.id}`}
            />
            <span id={`line-text-hint-${line.id}`} className="visually-hidden">
              {READONLY_HINT}
            </span>
          </div>
        )}
        <TimeField
          hideLabel
          label={`Начало строки ${number}`}
          value={line.start_ms}
          onCommit={(v) => withinSong(duration, v, () => run({ type: 'line/timing', lineId: line.id, startMs: v }))}
        />
        <TimeField
          hideLabel
          label={`Конец строки ${number}`}
          value={line.end_ms}
          onCommit={(v) => withinSong(duration, v, () => run({ type: 'line/timing', lineId: line.id, endMs: v }))}
        />
        <div className="row-actions">
          <button
            type="button"
            className="icon-button words-toggle"
            data-words-toggle=""
            aria-label={`Слова строки ${number}`}
            title={`Слова строки ${number}`}
            aria-describedby={`${wordsId}-count`}
            aria-expanded={open}
            aria-controls={open ? wordsId : undefined}
            onClick={onToggle}
          >
            <span aria-hidden="true">
              {open ? '▾' : '▸'} {line.words.length}
            </span>
          </button>
          <span id={`${wordsId}-count`} className="visually-hidden">
            Слов: {line.words.length}
          </span>
          {isLast ? (
            <Gap />
          ) : (
            <IconButton label={`Объединить строку ${number} со следующей`} icon="⤓" onClick={() => act(mergeLinesAction(line.id))} />
          )}
          <IconButton label={`Удалить строку ${number}`} icon="×" className="danger-icon" onClick={() => act({ type: 'line/delete', lineId: line.id })} />
        </div>
      </div>
      {open && (
        <fieldset className="lyrics-words" id={wordsId}>
          <legend className="visually-hidden">Слова строки {number}</legend>
          {line.words.length === 0 ? (
            <p className="muted">В строке нет слов.</p>
          ) : (
            <div className="lyrics-grid-head word-grid" aria-hidden="true">
              <span>Слово</span>
              <span>Начало</span>
              <span>Конец</span>
              <span />
            </div>
          )}
          {line.words.map((w, k) => {
            const lowWord = isLowConfidence(w.confidence)
            return (
              // Delete and merge change the word count, so the fields remount with
              // the shifted values and no stale draft survives.
              <div key={`${line.words.length}:${k}`} data-word-row="" className={`word-row word-grid${lowWord ? ' low-confidence' : ''}`}>
                <TextField
                  hideLabel
                  label={`Слово ${k + 1}`}
                  value={w.text}
                  commitEmpty
                  onCommit={(text) => run({ type: 'word/text', lineId: line.id, index: k, text })}
                />
                <TimeField
                  hideLabel
                  label={`Начало слова ${k + 1}`}
                  value={w.start_ms}
                  onCommit={(v) => withinSong(duration, v, () => run({ type: 'word/timing', lineId: line.id, index: k, startMs: v }))}
                />
                <TimeField
                  hideLabel
                  label={`Конец слова ${k + 1}`}
                  value={w.end_ms}
                  onCommit={(v) => withinSong(duration, v, () => run({ type: 'word/timing', lineId: line.id, index: k, endMs: v }))}
                />
                <div className="row-actions">
                  {lowWord && (
                    <span className="visually-hidden">
                      <LowConfidence />
                    </span>
                  )}
                  {k > 0 ? (
                    <IconButton label={`Разделить строку перед словом ${k + 1}`} icon="✂" onClick={() => act(splitLineAction(line.id, w.start_ms))} />
                  ) : (
                    <Gap />
                  )}
                  {k < line.words.length - 1 ? (
                    <IconButton label={`Объединить слово ${k + 1} со следующим`} icon="⤓" onClick={() => act({ type: 'word/merge', lineId: line.id, index: k })} />
                  ) : (
                    <Gap />
                  )}
                  <IconButton label={`Добавить слово после ${k + 1}`} icon="+" onClick={() => act({ type: 'word/insert', lineId: line.id, index: k })} />
                  <IconButton label={`Удалить слово ${k + 1}`} icon="×" className="danger-icon" onClick={() => act({ type: 'word/delete', lineId: line.id, index: k })} />
                </div>
              </div>
            )
          })}
        </fieldset>
      )}
    </li>
  )
}
