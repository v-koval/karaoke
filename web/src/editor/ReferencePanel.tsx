import { Fragment, useEffect, useId, useRef, useState } from 'react'
import { ApiError, isAbort } from '../api/client'
import { getRecognizedLyrics } from '../api/pipeline'
import { lyricsSearchEnabled, searchLyrics, type LyricsCandidate } from '../api/lyricsSearch'
import { alignReference, LOW_MATCH_RATIO, type AlignmentResult, type PreviewWord } from './lyricsAlign'
import { REFERENCE_APPLIED, type LyricsAction, type LyricsResult } from './lyricsReducer'
import type { Lyrics } from './types'

// Reference lyrics: take the text recognized by the last reprocess, find it
// (LRCLIB, only on the button, through the API) or paste a text, check it against the recognized words, preview, apply as one
// undoable lyrics edit. The reference text itself is never stored.

interface ReferencePanelProps {
  productionId: string
  lyrics: Lyrics
  dispatch(action: LyricsAction): LyricsResult
}

type Ready = Extract<AlignmentResult, { ok: true }>

/** A check result together with the lyrics it was computed against. */
interface Checked {
  result: AlignmentResult
  against: Lyrics
}

function clock(ms: number): string {
  const s = Math.round(ms / 1000)
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`
}

function candidateLabel(c: LyricsCandidate, durationMs: number): string {
  const parts = [`${c.track} — ${c.artist}`]
  if (c.album) parts.push(c.album)
  if (c.duration_ms !== null) {
    const diff = Math.round((c.duration_ms - durationMs) / 1000)
    const versus = diff === 0 ? 'как у записи' : `${diff > 0 ? '+' : '−'}${Math.abs(diff)} с от записи`
    parts.push(`${clock(c.duration_ms)} (${versus})`)
  }
  return parts.join(' · ')
}

function searchErrorText(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.status === 429) return 'Слишком часто, попробуйте через пару секунд'
    if (err.code === 'lyrics_search_disabled') return 'Поиск текстов выключен на сервере'
    if (err.code === 'lyrics_search_unavailable' || err.status >= 500) {
      return 'LRCLIB недоступен — попробуйте позже или вставьте текст вручную'
    }
    if (err.code === 'not_found' || err.status === 404) return 'Запись не найдена или нет доступа'
    if (err.status === 401 || err.status === 403) return 'Нет доступа — войдите снова'
    if (err.code === 'network_error' || err.status === 0) return 'Нет связи с сервером'
    if (err.code === 'invalid_request' || err.status === 400) return 'Некорректный запрос'
  }
  return 'Поиск не удался — попробуйте позже или вставьте текст вручную'
}

export function ReferencePanel({ productionId, lyrics, dispatch }: ReferencePanelProps) {
  const ids = useId()
  const bodyId = `${ids}-body`
  const textId = `${ids}-text`
  const [open, setOpen] = useState(false)
  const [enabled, setEnabled] = useState<boolean | null>(null)
  const [searching, setSearching] = useState(false)
  const [message, setMessage] = useState('')
  const [applyError, setApplyError] = useState('')
  const [candidates, setCandidates] = useState<LyricsCandidate[]>([])
  const [text, setText] = useState('')
  const [checked, setChecked] = useState<Checked | null>(null)
  const searchCtrl = useRef<AbortController | null>(null)
  const statusFailed = useRef(false)
  // undefined: not asked yet; null: none (or the request failed).
  const [recognized, setRecognized] = useState<string | null | undefined>(undefined)
  const textRef = useRef<HTMLTextAreaElement>(null)
  const result = checked?.result ?? null

  useEffect(() => {
    if (!open || enabled !== null) return
    const ctrl = new AbortController()
    lyricsSearchEnabled(ctrl.signal).then(setEnabled, (err) => {
      if (isAbort(err)) return
      statusFailed.current = true
      setEnabled(false)
    })
    return () => ctrl.abort()
  }, [open, enabled])
  useEffect(() => {
    if (!open || recognized !== undefined) return
    const ctrl = new AbortController()
    getRecognizedLyrics(productionId, ctrl.signal).then(setRecognized, (err) => {
      if (!isAbort(err)) setRecognized(null)
    })
    return () => ctrl.abort()
  }, [open, recognized, productionId])
  useEffect(() => () => searchCtrl.current?.abort(), [])
  // A preview belongs to the lyrics it was checked against.
  useEffect(() => setChecked(null), [lyrics])

  const toggle = () => {
    if (open && statusFailed.current) {
      // The status request failed: ask the server again on the next open.
      statusFailed.current = false
      setEnabled(null)
    }
    setOpen(!open)
  }

  const clearCheck = () => {
    setChecked(null)
    setApplyError('')
  }

  const search = async () => {
    searchCtrl.current?.abort()
    const ctrl = new AbortController()
    searchCtrl.current = ctrl
    setSearching(true)
    setMessage('Ищу…')
    setCandidates([])
    try {
      const found = await searchLyrics(productionId, lyrics.duration_ms, ctrl.signal)
      setCandidates(found)
      setMessage(found.length > 0 ? `Найдено вариантов: ${found.length}` : 'Ничего не найдено')
    } catch (err) {
      if (isAbort(err)) return
      if (err instanceof ApiError && err.code === 'lyrics_search_disabled') setEnabled(false)
      setMessage(searchErrorText(err))
    } finally {
      if (searchCtrl.current === ctrl) setSearching(false)
    }
  }

  const backToText = () => {
    clearCheck()
    textRef.current?.focus()
  }

  const apply = () => {
    if (!checked?.result.ok) return
    if (checked.against !== lyrics) {
      setChecked(null)
      setApplyError('Текст изменился после сверки — сверьте ещё раз')
      return
    }
    const out = dispatch({ type: 'lyrics/replace', lyrics: checked.result.lyrics })
    if (out.applied) {
      clearCheck()
      setMessage(REFERENCE_APPLIED)
      textRef.current?.focus()
    } else {
      setApplyError(out.error ?? 'Текст уже совпадает с эталоном')
    }
  }

  return (
    <div className="reference-panel">
      <button type="button" aria-expanded={open} aria-controls={open ? bodyId : undefined} onClick={toggle}>
        Эталонный текст
      </button>
      {open && (
        <div id={bodyId} className="reference-body">
          {recognized && (
            <div className="reference-recognized">
              <button
                type="button"
                onClick={() => {
                  setText(recognized)
                  clearCheck()
                }}
              >
                Распознано при повторной обработке
              </button>
              <p className="hint">Текст, который распознала последняя повторная обработка с сохранённым текстом</p>
            </div>
          )}
          {enabled && (
            <div className="reference-search">
              <button type="button" onClick={() => void search()} disabled={searching}>
                Найти в LRCLIB
              </button>
              <p className="hint">В lrclib.net будут отправлены только название и исполнитель</p>
            </div>
          )}
          <p role="status" aria-live="polite" className="reference-message">
            {message}
          </p>
          {candidates.length > 0 && (
            <ul className="reference-candidates" aria-label="Найденные тексты">
              {candidates.map((c, i) => (
                <li key={i}>
                  <button
                    type="button"
                    onClick={() => {
                      setText(c.plain_lyrics)
                      clearCheck()
                    }}
                  >
                    {candidateLabel(c, lyrics.duration_ms)}
                  </button>
                </li>
              ))}
            </ul>
          )}
          <label htmlFor={textId}>Эталонный текст песни</label>
          <textarea
            id={textId}
            ref={textRef}
            rows={10}
            value={text}
            onChange={(e) => {
              setText(e.target.value)
              clearCheck()
            }}
          />
          <div className="actions">
            <button
              type="button"
              onClick={() => {
                setApplyError('')
                setChecked({ result: alignReference(lyrics, text), against: lyrics })
              }}
              disabled={text.trim() === ''}
            >
              Сверить
            </button>
          </div>
          {applyError && (
            <p className="field-error" role="alert">
              {applyError}
            </p>
          )}
          {result && !result.ok && (
            <p className="field-error" role="alert">
              {result.error}
            </p>
          )}
          {result?.ok && <ReferencePreview result={result} onApply={apply} onBack={backToText} />}
        </div>
      )}
    </div>
  )
}

function ReferencePreview({ result, onApply, onBack }: { result: Ready; onApply(): void; onBack(): void }) {
  const s = result.stats
  return (
    <div className="reference-preview">
      <p aria-live="polite">{`Оставлено ${s.kept} · заменено ${s.replaced} · добавлено ${s.inserted} · удалено ${s.removed} · не размещено ${s.unplaced}`}</p>
      <p className="hint">Добавленные слова получат примерное время и будут подсвечены для проверки.</p>
      {result.matchRatio < LOW_MATCH_RATIO && (
        <p className="notice" role="alert">
          Совпало мало слов — похоже, это текст другой песни или версии. Проверьте предпросмотр перед применением.
        </p>
      )}
      <ol className="reference-lines">
        {result.lines.map((line, i) => (
          <li key={i} className={line.placed ? undefined : 'reference-unplaced'}>
            {line.words.map((w, j) => (
              <Fragment key={j}>
                {j > 0 ? ' ' : null}
                <PreviewWordView word={w} />
              </Fragment>
            ))}
            {!line.placed && <span className="ref-tag"> (не размещена)</span>}
          </li>
        ))}
      </ol>
      {result.unplaced.length > 0 && (
        <div className="reference-unplaced-list">
          <p>Не удалось разместить, вставьте вручную:</p>
          <ul>
            {result.unplaced.map((u, i) => (
              <li key={i}>{u}</li>
            ))}
          </ul>
        </div>
      )}
      <div className="actions">
        <button type="button" className="primary" onClick={onApply}>
          Применить
        </button>
        <button type="button" onClick={onBack}>
          Назад к тексту
        </button>
      </div>
    </div>
  )
}

function PreviewWordView({ word }: { word: PreviewWord }) {
  switch (word.kind) {
    case 'kept':
      return <span className="ref-word">{word.text}</span>
    case 'replaced':
      return (
        <span className="ref-word ref-replaced">
          <span className="visually-hidden">замена: </span>
          <del>{word.old}</del>
          {' → '}
          <ins>{word.text}</ins>
        </span>
      )
    case 'inserted':
      return (
        <ins className="ref-word ref-inserted" title="Добавлено, время примерное">
          <span className="visually-hidden">добавлено: </span>
          {word.text}
        </ins>
      )
    case 'removed':
      return (
        <del className="ref-word ref-removed">
          <span className="visually-hidden">удалено: </span>
          {word.old}
        </del>
      )
  }
}
