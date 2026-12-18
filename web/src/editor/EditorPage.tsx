import { useCallback, useEffect, useMemo, useRef, useState, type KeyboardEvent } from 'react'
import { Link, useParams } from 'react-router-dom'
import { getProduction, type Production } from '../api/productions'
import { PublishDialog } from '../packages/PublishDialog'
import { LeaveGuard } from './LeaveGuard'
import { LyricsEditor } from './LyricsEditor'
import { LyricsTimeline } from './LyricsTimeline'
import { EditorTabs } from './EditorTabs'
import { createMediaClock, MediaClockContext } from './mediaClock'
import { MetadataForm } from './MetadataForm'
import { NoteInspector } from './NoteInspector'
import { PianoRoll } from './PianoRoll'
import { PreviewPanel } from './PreviewPanel'
import { ReferencePanel } from './ReferencePanel'
import { RevisionProvider, useRevision, type SaveStatus } from './RevisionProvider'
import { beatLengthAt, copyNotesAction, newId, type NoteRef } from './scoreReducer'
import { TempoEditor } from './TempoEditor'
import { TrackPanel } from './TrackPanel'
import { useMediaQuery } from './useMediaQuery'
import { VisualizerSettings } from './VisualizerSettings'
import './editor.css'

/** /productions/:id/editor — loads the current revision and autosaves edits as child revisions. */
export function EditorPage() {
  const { id = '' } = useParams()
  return (
    <RevisionProvider key={id} productionId={id}>
      <LeaveGuard />
      <EditorBody productionId={id} />
    </RevisionProvider>
  )
}

const STATUS_TEXT: Record<SaveStatus['state'], string> = {
  saved: 'Сохранено',
  pending: 'Есть несохранённые изменения',
  saving: 'Сохранение…',
  offline: 'Нет связи — изменения пока только в этой вкладке',
  conflict: 'Конфликт версий — автосохранение остановлено',
  invalid: 'Изменения не сохранены: ошибки проверки',
  error: 'Не удалось сохранить',
}

function isTextTarget(target: EventTarget): boolean {
  const el = target as HTMLElement
  return el.isContentEditable || ['INPUT', 'TEXTAREA', 'SELECT'].includes(el.tagName)
}

function EditorBody({ productionId }: { productionId: string }) {
  const rev = useRevision()
  const wide = useMediaQuery('(min-width: 768px)')
  const [production, setProduction] = useState<Production | null>(null)
  const [activeId, setActiveId] = useState<string | null>(null)
  const [rawSelection, setSelection] = useState<NoteRef[]>([])
  const [soloed, setSoloed] = useState<ReadonlySet<string>>(new Set())
  const [reloadError, setReloadError] = useState(false)
  const [lyricLine, setLyricLine] = useState<string | null>(null)
  const toggleLyricLine = useCallback((id: string) => setLyricLine((cur) => (cur === id ? null : id)), [])
  const [publishing, setPublishing] = useState(false)
  const publishTrigger = useRef<HTMLButtonElement>(null)
  const closePublish = useCallback(() => {
    setPublishing(false)
    publishTrigger.current?.focus()
  }, [])
  // The single media position shared by the preview, the piano roll playhead and lyric highlighting.
  const clock = useMemo(() => createMediaClock(), [])
  const onMetadataSaved = useCallback((p: Production) => setProduction(p), [])

  useEffect(() => {
    const ctrl = new AbortController()
    getProduction(productionId, ctrl.signal).then(setProduction, () => {
      // The title is cosmetic; revision loading reports real errors.
    })
    return () => ctrl.abort()
  }, [productionId])

  // Full-page exits (reload, closing the tab) get the browser's prompt;
  // in-app navigation is held by LeaveGuard.
  useEffect(() => {
    if (!rev.dirty) return
    const onBeforeUnload = (ev: BeforeUnloadEvent) => ev.preventDefault()
    window.addEventListener('beforeunload', onBeforeUnload)
    return () => window.removeEventListener('beforeunload', onBeforeUnload)
  }, [rev.dirty])

  const score = rev.score
  const activeTrackId = score?.tracks.some((t) => t.id === activeId) ? activeId! : (score?.tracks[0]?.id ?? '')
  // Drop selected notes that no longer exist (after delete or undo).
  const selection = useMemo(
    () => rawSelection.filter((r) => score?.tracks.find((t) => t.id === r.trackId)?.notes.some((n) => n.id === r.noteId)),
    [rawSelection, score],
  )

  const reload = async () => {
    const message = rev.save.state === 'conflict'
      ? 'Загрузить текущую версию с сервера? Ваши несохранённые изменения будут отброшены (сначала можно скачать локальную копию).'
      : null
    if (message && !window.confirm(message)) return
    setReloadError(false)
    try {
      await rev.reloadFromServer()
      setSelection([])
    } catch {
      setReloadError(true)
    }
  }

  // A deleted line cannot stay selected (undo would otherwise reopen it).
  useEffect(() => {
    if (lyricLine && rev.lyrics && !rev.lyrics.lines.some((l) => l.id === lyricLine)) setLyricLine(null)
  }, [rev.lyrics, lyricLine])

  const header = (
    <header className="editor-header">
      <p>
        <Link to={`/productions/${encodeURIComponent(productionId)}`}>← К постановке</Link>
      </p>
      <h1>Редактор{production ? `: ${production.title}` : ''}</h1>
      {rev.revision && (
        <p className="muted">
          Ревизия {rev.revision.number} · версия {rev.revision.version}
        </p>
      )}
    </header>
  )

  if (rev.load !== 'ready' || !score) {
    return (
      <div className="page editor-page">
        {header}
        {rev.load === 'loading' && <p className="muted">Загрузка редактора…</p>}
        {rev.load === 'no-revision' && (
          <p className="card notice" role="note">
            Черновик ещё не готов: у постановки нет текущей ревизии. Дождитесь окончания обработки.
          </p>
        )}
        {rev.load === 'error' && (
          <div role="alert">
            <p>Не удалось загрузить ревизию.</p>
            <button type="button" onClick={() => void reload()}>
              Повторить
            </button>
          </div>
        )}
      </div>
    )
  }

  const undo = () => rev.dispatch({ type: 'history/undo' })
  const redo = () => rev.dispatch({ type: 'history/redo' })
  const onKeyDown = (ev: KeyboardEvent<HTMLDivElement>) => {
    if (!(ev.ctrlKey || ev.metaKey) || ev.altKey || isTextTarget(ev.target)) return
    const key = ev.key.toLowerCase()
    // Inside the lyrics section the shortcuts undo lyrics edits, elsewhere score edits.
    const inLyrics = (ev.target as HTMLElement).closest?.('.lyrics-section') != null
    const doUndo = inLyrics ? () => rev.dispatchLyrics({ type: 'history/undo' }) : undo
    const doRedo = inLyrics ? () => rev.dispatchLyrics({ type: 'history/redo' }) : redo
    if (key === 'z') {
      ev.preventDefault()
      if (ev.shiftKey) doRedo()
      else doUndo()
    } else if (key === 'y' && !ev.shiftKey) {
      ev.preventDefault()
      doRedo()
    }
  }

  const selectedNotes = selection
    .map((r) => score.tracks.find((t) => t.id === r.trackId)?.notes.find((n) => n.id === r.noteId))
    .filter((n) => n !== undefined)

  const addNote = () => {
    const last = selectedNotes.length ? Math.max(...selectedNotes.map((n) => n.start_ms + n.duration_ms)) : 0
    const startMs = last >= score.duration_ms ? 0 : last
    const noteId = newId()
    rev.dispatch({
      type: 'note/added',
      trackId: activeTrackId,
      note: { id: noteId, pitch: 60, start_ms: startMs, duration_ms: beatLengthAt(score, startMs), velocity: 100 },
    })
    setSelection([{ trackId: activeTrackId, noteId }])
  }

  const copy = () => {
    const from = Math.min(...selectedNotes.map((n) => n.start_ms))
    const to = Math.max(...selectedNotes.map((n) => n.start_ms + n.duration_ms))
    const action = copyNotesAction(selection, to - from)
    rev.dispatch(action)
    if (action.type === 'notes/copied') setSelection(action.notes.map((n) => ({ trackId: n.trackId, noteId: n.newId })))
  }

  const remove = () => {
    rev.dispatch({ type: 'notes/deleted', notes: selection })
    setSelection([])
  }

  const toggleSolo = (trackId: string) =>
    setSoloed((prev) => {
      const next = new Set(prev)
      if (next.has(trackId)) next.delete(trackId)
      else next.add(trackId)
      return next
    })

  const save = rev.save
  const lyrics = rev.lyrics
  const visualizer = rev.visualizer
  return (
    <MediaClockContext.Provider value={clock}>
    <div className="page editor-page" onKeyDown={onKeyDown}>
      {header}
      <div className="save-bar">
        <p role="status" aria-live="polite" aria-label="Состояние сохранения" className={`save-state save-${save.state}`}>
          {STATUS_TEXT[save.state]}
        </p>
        {(save.state === 'offline' || save.state === 'error') && (
          <button type="button" onClick={rev.retry}>
            Повторить сохранение
          </button>
        )}
        <button ref={publishTrigger} type="button" className="primary publish-open" onClick={() => setPublishing(true)} disabled={save.state === 'conflict'}>
          Опубликовать…
        </button>
      </div>

      {publishing && (
        <PublishDialog
          productionId={productionId}
          score={score}
          dirty={rev.dirty}
          saveNow={rev.saveNow}
          latestRevisionId={rev.latestRevisionId}
          onClose={closePublish}
          unpublished={!!production?.unpublished_at}
        />
      )}

      {save.state === 'conflict' && (
        <div className="card conflict" role="alert">
          <p>
            <strong>Конфликт версий.</strong> На сервере уже есть более новая ревизия
            {save.conflict?.currentVersion ? ` (версия ${save.conflict.currentVersion})` : ''}. Ваши изменения не сохранены на
            сервере и не будут перезаписаны автоматически. Скачайте локальную копию или загрузите версию с сервера.
          </p>
          <div className="actions">
            <button type="button" onClick={rev.downloadLocalCopy}>
              Скачать локальную копию (JSON)
            </button>
            <button type="button" onClick={() => void reload()}>
              Загрузить версию с сервера
            </button>
          </div>
          {reloadError && <p className="field-error">Не удалось загрузить версию с сервера. Повторите попытку.</p>}
        </div>
      )}

      {save.state === 'invalid' && save.fieldErrors.length > 0 && (
        <div className="card conflict" role="alert">
          <p>Сервер или проверка отклонили изменения:</p>
          <ul>
            {save.fieldErrors.map((f, i) => (
              <li key={i}>
                {f.document ? `${f.document} ` : ''}{f.path}: {f.message}
              </li>
            ))}
          </ul>
        </div>
      )}

      <section className="editor-section" aria-labelledby="preview-heading">
        <h2 id="preview-heading">Предпросмотр</h2>
        <PreviewPanel
          productionId={productionId}
          revisionId={rev.latestRevisionId}
          durationMs={score.duration_ms}
          dirty={rev.dirty}
          saveNow={rev.saveNow}
        />
      </section>

      <EditorTabs
        label="Разделы редактора"
        tabs={[
          {
            id: 'design',
            label: 'Оформление',
            panel: (
              <div className="editor-settings">
                {visualizer && (
                  <section className="editor-section" aria-labelledby="visualizer-heading">
                    <h2 id="visualizer-heading">Оформление</h2>
                    <VisualizerSettings productionId={productionId} title={production?.title ?? ''} artist={production?.artist ?? ''} visualizer={visualizer} onChange={rev.setVisualizer} />
                  </section>
                )}
                <section className="editor-section" aria-labelledby="metadata-heading">
                  <h2 id="metadata-heading">Метаданные постановки</h2>
                  {production ? <MetadataForm production={production} onSaved={onMetadataSaved} /> : <p className="muted">Загрузка метаданных…</p>}
                </section>
              </div>
            ),
          },
          {
            id: 'text',
            label: 'Текст',
            panel: (
              <>
              {lyrics && (
                <section className="editor-section lyrics-section" aria-labelledby="lyrics-heading">
                  <h2 id="lyrics-heading">Текст и тайминг</h2>
                  <ReferencePanel productionId={productionId} lyrics={lyrics} dispatch={rev.dispatchLyrics} />
                  <LyricsTimeline lyrics={lyrics} selectedLineId={lyricLine} onSelectLine={setLyricLine} dispatch={rev.dispatchLyrics} />
                  <LyricsEditor
                    lyrics={lyrics}
                    canUndo={!!rev.lyricsHistory?.past.length}
                    canRedo={!!rev.lyricsHistory?.future.length}
                    dispatch={rev.dispatchLyrics}
                    selectedLineId={lyricLine}
                    onSelectLine={toggleLyricLine}
                  />
                </section>
              )}
              </>
            ),
          },
          {
            id: 'music',
            label: 'Музыка',
            panel: (
              <>
              {!wide ? (
                <p className="card notice" role="note">
                  Пианоролл доступен на экранах шириной от 768 px (планшет или компьютер). На телефоне доступны текст, тайминг,
                  предпросмотр и оформление; редактирование нот здесь недоступно.
                </p>
              ) : score.tracks.length === 0 ? (
                <p className="card notice">В партитуре нет дорожек.</p>
              ) : (
                <div className="editor-layout">
                  <TrackPanel
                    score={score}
                    activeTrackId={activeTrackId}
                    onActivate={(trackId) => {
                      setActiveId(trackId)
                      setSelection([])
                    }}
                    soloed={soloed}
                    onToggleSolo={toggleSolo}
                    dispatch={rev.dispatch}
                  />
                  <div className="editor-main">
                    <PianoRoll
                      score={score}
                      activeTrackId={activeTrackId}
                      selection={selection}
                      onSelect={setSelection}
                      dispatch={rev.dispatch}
                      soloed={soloed}
                      tools={
                        <>
                          <div className="editor-toolbar" role="toolbar" aria-label="Правка">
                            <button type="button" onClick={undo} disabled={!rev.history?.past.length}>
                              Отменить
                            </button>
                            <button type="button" onClick={redo} disabled={!rev.history?.future.length}>
                              Повторить
                            </button>
                          </div>
                          <span className="toolbar-sep" aria-hidden="true" />
                          <div className="editor-toolbar" role="toolbar" aria-label="Инструменты нот">
                            <button type="button" onClick={addNote}>
                              Добавить ноту
                            </button>
                            <button type="button" onClick={copy} disabled={selection.length === 0}>
                              Копировать
                            </button>
                            <button
                              type="button"
                              onClick={() => rev.dispatch({ type: 'notes/quantized', notes: selection })}
                              disabled={selection.length === 0}
                              title="Сдвинуть начало выбранных нот к ближайшей доле, сохранив длительность"
                            >
                              Квантовать
                            </button>
                            <button type="button" onClick={remove} disabled={selection.length === 0}>
                              Удалить
                            </button>
                          </div>
                        </>
                      }
                    />
                  </div>
                  <div className="editor-bottom">
                    <NoteInspector score={score} selection={selection} dispatch={rev.dispatch} />
                    <TempoEditor score={score} dispatch={rev.dispatch} />
                  </div>
                </div>
              )}
              </>
            ),
          },
        ]}
      />
    </div>
    </MediaClockContext.Provider>
  )
}
