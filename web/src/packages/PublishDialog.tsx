import { useCallback, useEffect, useId, useRef, useState, type KeyboardEvent } from 'react'
import { Link } from 'react-router-dom'
import {
  accompanimentLabels,
  readAccompanimentPreference,
  writeAccompanimentPreference,
  type AccompanimentMode,
} from '../accompaniment'
import { ApiError, isAbort } from '../api/client'
import { cancelJob, isActiveJob, listJobs, retryJob, type Job } from '../api/jobs'
import { listPackages, publishedPackageId, renderRevision, type RenderRequest } from '../api/packages'
import { listSoundFonts, type SoundFont } from '../api/previews'
import { useOptionalAuth } from '../auth/AuthProvider'
import type { Score } from '../editor/types'
import './player.css'

export interface PublishDialogProps {
  productionId: string
  /** The editor's score (including unsaved edits), to detect a silent score. */
  score: Score | null
  /** Unsaved edits are saved before rendering. */
  dirty: boolean
  saveNow(): Promise<void>
  /** The newest stored revision, read after saving. */
  latestRevisionId(): string | null
  /** Called when the dialog closes; the caller returns focus to its trigger. */
  onClose(): void
  pollMs?: number
  /** An admin took the production out of the catalog: a new package stays hidden too. */
  unpublished?: boolean
}

const FOCUSABLE = 'a[href], button:not([disabled]), select:not([disabled]), input:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'

export const POLL_MS = 1000
const RENDER_KIND = 'render_package'

type Phase = 'idle' | 'saving' | 'requesting' | 'rendering' | 'finishing' | 'done' | 'failed' | 'cancelled'

/** Notes the server renders: those of unmuted tracks with volume above zero (packages.audibleNotes). */
export function audibleNoteCount(score: Score | null): number {
  if (!score) return 0
  return score.tracks.reduce((n, t) => (!t.muted && t.volume > 0 ? n + t.notes.length : n), 0)
}

const CODE_MESSAGES: Record<string, string> = {
  review_required: 'Сначала подтвердите проверку партитуры и текста.',
  stale_revision: 'На сервере есть более новая ревизия. Обновите редактор и проверьте её перед публикацией.',
  empty_score: 'В партитуре нет слышимых нот. Подтвердите, что тишина намеренная.',
  invalid_soundfont: 'Выбранный SoundFont недоступен. Выберите другой.',
}

function requestMessage(err: unknown): string {
  if (err instanceof ApiError) {
    if (CODE_MESSAGES[err.code]) return CODE_MESSAGES[err.code]
    if (err.status === 0) return 'Нет связи с сервером — попробуйте ещё раз.'
    if (err.status === 401) return 'Сессия истекла — войдите снова.'
    if (err.status === 403) return 'Недостаточно прав для публикации этой постановки.'
    if (err.status === 404) return 'Ревизия или постановка не найдена.'
    if (err.status >= 500) return 'Ошибка сервера — попробуйте позже.'
    return err.message
  }
  return 'Не удалось запросить рендер.'
}

function outputRenderConfigHash(output: unknown): string | null {
  if (!output || typeof output !== 'object') return null
  const hash = (output as Record<string, unknown>).render_config_hash
  return typeof hash === 'string' && hash ? hash : null
}

/**
 * Publication of the production's current revision as a karaoke package.
 * The operator must confirm the review and select an accompaniment. Synth
 * requires a SoundFont and, for a score without audible notes, confirmation
 * of intentional silence. Unsaved edits are saved first; the newest stored
 * revision is rendered. Progress follows only the production's render_package
 * job (also one already running when the dialog opens), polled until it is
 * terminal and stopped when the dialog closes.
 */
export function PublishDialog({ productionId, score, dirty, saveNow, latestRevisionId, onClose, pollMs = POLL_MS, unpublished = false }: PublishDialogProps) {
  const ids = useId()
  const auth = useOptionalAuth()
  const expireRef = useRef(auth?.expire)
  expireRef.current = auth?.expire

  const [soundFonts, setSoundFonts] = useState<SoundFont[] | null>(null)
  const [sfError, setSfError] = useState(false)
  const [soundFontId, setSoundFontId] = useState('')
  const [mode, setMode] = useState<AccompanimentMode>(() => readAccompanimentPreference())
  const [reviewed, setReviewed] = useState(false)
  const [silenceOk, setSilenceOk] = useState(false)
  const [phase, setPhase] = useState<Phase>('idle')
  const [progress, setProgress] = useState(0)
  const [offline, setOffline] = useState(false)
  const [alert, setAlert] = useState<string | null>(null)
  const [jobId, setJobId] = useState<string | null>(null)
  const [packageId, setPackageId] = useState<string | null>(null)

  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const ctrlRef = useRef<AbortController | null>(null)
  const renderConfigHashRef = useRef<string | null>(null)
  const submissionStarted = useRef(false)
  const operationRef = useRef(0)
  const disposed = useRef(false)
  const dialogRef = useRef<HTMLDivElement>(null)

  const silent = audibleNoteCount(score) === 0

  const stopPolling = useCallback(() => {
    ctrlRef.current?.abort()
    ctrlRef.current = null
    if (timerRef.current !== null) clearTimeout(timerRef.current)
    timerRef.current = null
  }, [])

  const handleAuth = (err: unknown) => {
    if (err instanceof ApiError && err.status === 401) expireRef.current?.()
  }

  /** Resolves the published package by job output, else by exact revision and render configuration. */
  const finish = useCallback(async (job: Job, ctrl: AbortController) => {
    setProgress(100)
    let id = publishedPackageId(job)
    const configHash = outputRenderConfigHash(job.output) ?? renderConfigHashRef.current
    if (!id && configHash) {
      setPhase('finishing')
      const packages = await listPackages(productionId, ctrl.signal)
      id = packages.find((p) => p.revision_id === job.revision_id && p.render_config_hash === configHash)?.id ?? null
    }
    if (disposed.current || ctrl.signal.aborted) return
    if (!id) {
      setPhase('failed')
      setAlert('Рендер завершён, но опубликованный пакет не найден. Обновите список пакетов.')
      return
    }
    setPackageId(id)
    setPhase('done')
  }, [productionId])

  const poll = useCallback((id: string, ctrl: AbortController, delay: number) => {
    timerRef.current = setTimeout(async () => {
      timerRef.current = null
      if (disposed.current || ctrl.signal.aborted) return
      try {
        const job = (await listJobs(productionId, ctrl.signal)).find((j) => j.id === id && j.kind === RENDER_KIND)
        if (disposed.current || ctrl.signal.aborted) return
        setOffline(false)
        if (!job) {
          setPhase('failed')
          setAlert('Задание рендера не найдено.')
          return
        }
        if (isActiveJob(job)) {
          setProgress(job.progress)
          poll(id, ctrl, pollMs)
          return
        }
        if (job.status === 'cancelled') {
          setPhase('cancelled')
          setAlert('Рендер отменён.')
          return
        }
        if (job.status !== 'succeeded') {
          setPhase('failed')
          setAlert(`Рендер не удался: ${job.error?.message ?? 'неизвестная ошибка'}`)
          return
        }
        await finish(job, ctrl)
      } catch (err) {
        if (isAbort(err) || disposed.current || ctrl.signal.aborted) return
        handleAuth(err)
        if (err instanceof ApiError && (err.status === 401 || err.status === 403 || err.status === 404)) {
          setPhase('failed')
          setAlert(requestMessage(err))
          return
        }
        // Offline or transient: the job keeps running on the server.
        setOffline(true)
        poll(id, ctrl, pollMs)
      }
    }, delay)
  }, [finish, pollMs, productionId])

  const track = useCallback((id: string, delay: number, configHash: string | null = null) => {
    stopPolling()
    const ctrl = new AbortController()
    ctrlRef.current = ctrl
    renderConfigHashRef.current = configHash
    setJobId(id)
    setPhase('rendering')
    poll(id, ctrl, delay)
  }, [poll, stopPolling])

  // SoundFonts, an already running render_package job; cleanup on close.
  useEffect(() => {
    disposed.current = false
    submissionStarted.current = false
    operationRef.current += 1
    const ctrl = new AbortController()
    listSoundFonts(ctrl.signal).then(setSoundFonts, (err) => {
      if (isAbort(err)) return
      handleAuth(err)
      setSfError(true)
    })
    listJobs(productionId, ctrl.signal).then(
      (jobs) => {
        // A late mount lookup must not replace a job/result selected by submit.
        if (submissionStarted.current || disposed.current || ctrl.signal.aborted) return
        const active = jobs.filter((j) => j.kind === RENDER_KIND && isActiveJob(j)).at(-1)
        if (!active) return
        setProgress(active.progress)
        track(active.id, pollMs)
      },
      () => {
        // Not knowing about a running job only means it is found on render.
      },
    )
    dialogRef.current?.focus()
    return () => {
      disposed.current = true
      ctrl.abort()
      stopPolling()
    }
  }, [productionId, pollMs, stopPolling, track])

  // A focused control that becomes disabled or disappears (loading, rendering)
  // drops focus to <body>, behind the backdrop: bring it back to the dialog.
  // Focus held elsewhere (the editor's leave dialog stacked above) is left alone.
  useEffect(() => {
    const dialog = dialogRef.current
    const active = document.activeElement
    if (dialog && (active === null || active === document.body)) dialog.focus()
  })

  /** Keeps Tab/Shift+Tab inside the dialog (keydown only, so the editor's leave dialog keeps priority). */
  const trapTab = (e: KeyboardEvent<HTMLDivElement>) => {
    const dialog = dialogRef.current
    if (e.key !== 'Tab' || !dialog) return
    const items = [...dialog.querySelectorAll<HTMLElement>(FOCUSABLE)]
    const active = document.activeElement
    if (items.length === 0) {
      e.preventDefault()
      dialog.focus()
      return
    }
    const first = items[0]
    const last = items[items.length - 1]
    if (e.shiftKey && (active === first || active === dialog || !items.includes(active as HTMLElement))) {
      e.preventDefault()
      last.focus()
    } else if (!e.shiftKey && (active === last || !dialog.contains(active))) {
      e.preventDefault()
      first.focus()
    }
  }

  const busy = phase === 'saving' || phase === 'requesting' || phase === 'rendering' || phase === 'finishing'
  const canSubmit = !busy && phase !== 'done' && reviewed &&
    (mode === 'demucs_no_vocals' || (!!soundFontId && (!silent || silenceOk)))

  const selectMode = (next: AccompanimentMode) => {
    setMode(next)
    writeAccompanimentPreference(next)
  }

  const submit = async () => {
    if (!canSubmit) return
    const operation = ++operationRef.current
    submissionStarted.current = true
    stopPolling()
    renderConfigHashRef.current = null
    setAlert(null)
    setOffline(false)
    setPackageId(null)
    if (dirty) {
      setPhase('saving')
      try {
        await saveNow()
      } catch {
        if (disposed.current || operation !== operationRef.current) return
        setPhase('idle')
        setAlert('Не удалось сохранить правки — публикация не начата. Исправьте ошибки сохранения и повторите.')
        return
      }
      if (disposed.current || operation !== operationRef.current) return
    }
    const revisionId = latestRevisionId()
    if (!revisionId) {
      setPhase('idle')
      setAlert('Нет сохранённой ревизии для публикации.')
      return
    }
    setPhase('requesting')
    setProgress(0)
    const ctrl = new AbortController()
    ctrlRef.current = ctrl
    try {
      const request: RenderRequest = mode === 'synth'
        ? { accompaniment_mode: 'synth' as const, soundfont_id: soundFontId, reviewed: true, allow_empty_score: silent && silenceOk }
        : { accompaniment_mode: 'demucs_no_vocals' as const, reviewed: true, allow_empty_score: false }
      const res = await renderRevision(revisionId, request, ctrl.signal)
      if (disposed.current || ctrl.signal.aborted || operation !== operationRef.current) return
      if (res.package) {
        setPackageId(res.package.id)
        setProgress(100)
        setPhase('done')
        return
      }
      if (!res.job) throw new ApiError(500, 'internal_error', 'empty render result')
      track(res.job.id, pollMs, res.render_config_hash)
    } catch (err) {
      if (isAbort(err) || disposed.current || operation !== operationRef.current) return
      handleAuth(err)
      setPhase('idle')
      setAlert(requestMessage(err))
    }
  }

  const cancel = async () => {
    if (!jobId) return
    try {
      await cancelJob(jobId)
      if (disposed.current) return
      stopPolling()
      setPhase('cancelled')
      setAlert('Рендер отменён.')
    } catch (err) {
      if (disposed.current) return
      handleAuth(err)
      // 409: the job finished meanwhile; polling reports its outcome.
      if (!(err instanceof ApiError && err.status === 409)) setAlert(requestMessage(err))
    }
  }

  const retry = async () => {
    if (!jobId) return
    const operation = ++operationRef.current
    const id = jobId
    const configHash = renderConfigHashRef.current
    setAlert(null)
    try {
      await retryJob(id)
      if (disposed.current || operation !== operationRef.current) return
      setProgress(0)
      track(id, pollMs, configHash)
    } catch (err) {
      if (disposed.current || operation !== operationRef.current) return
      handleAuth(err)
      setAlert(requestMessage(err))
    }
  }

  const close = () => {
    if (phase === 'saving' || phase === 'requesting') return
    onClose()
  }

  return (
    <div className="publish-backdrop">
      <div
        ref={dialogRef}
        tabIndex={-1}
        className="card publish-dialog"
        role="dialog"
        aria-modal="true"
        aria-labelledby={`${ids}-title`}
        onKeyDown={(e) => {
          if (e.key === 'Escape') {
            e.stopPropagation()
            close()
          } else trapTab(e)
        }}
      >
        <h2 id={`${ids}-title`}>Публикация пакета</h2>
        <p className="muted">
          Будет отрендерена и опубликована текущая ревизия: выбранный аккомпанемент, видео и тайминг текста.
          {dirty && ' Несохранённые правки сначала будут сохранены.'}
        </p>
        {unpublished && (
          <p className="notice" role="note">
            Постановка снята с публикации: новый пакет будет собран, но участники увидят его только после того, как
            администратор вернёт постановку в каталог.
          </p>
        )}

        <fieldset className="publish-mode">
          <legend>Аккомпанемент</legend>
          <label className="inline-field">
            <input type="radio" name={`${ids}-mode`} checked={mode === 'synth'} disabled={busy} onChange={() => selectMode('synth')} />
            {accompanimentLabels.synth}
          </label>
          <label className="inline-field">
            <input type="radio" name={`${ids}-mode`} checked={mode === 'demucs_no_vocals'} disabled={busy} onChange={() => selectMode('demucs_no_vocals')} />
            {accompanimentLabels.demucs_no_vocals}
          </label>
        </fieldset>

        {mode === 'synth' && (
          <div className="field">
            <label htmlFor={`${ids}-sf`}>SoundFont</label>
            <select
              id={`${ids}-sf`}
              value={soundFontId}
              onChange={(e) => setSoundFontId(e.target.value)}
              disabled={busy || !soundFonts?.length}
            >
              <option value="">{soundFonts?.length === 0 ? 'Нет загруженных SoundFont' : 'Выберите SoundFont'}</option>
              {soundFonts?.map((sf) => (
                <option key={sf.id} value={sf.id}>
                  {sf.name} {sf.version}
                </option>
              ))}
            </select>
            {sfError && <span className="field-error">Не удалось загрузить список SoundFont</span>}
          </div>
        )}

        <label className="publish-check">
          <input type="checkbox" checked={reviewed} disabled={busy} onChange={(e) => setReviewed(e.target.checked)} />
          Я прослушал(а) предпросмотр и проверил(а) ноты, текст и тайминг
        </label>
        {mode === 'synth' && silent && (
          <label className="publish-check">
            <input type="checkbox" checked={silenceOk} disabled={busy} onChange={(e) => setSilenceOk(e.target.checked)} />
            Тишина намеренная: в партитуре нет слышимых нот, опубликовать без аккомпанемента
          </label>
        )}

        <div role="status" aria-live="polite" className="publish-status">
          {phase === 'saving' && 'Сохранение правок перед публикацией…'}
          {phase === 'requesting' && 'Запрос рендера…'}
          {phase === 'rendering' && (
            <>
              Рендер пакета… {progress}%{' '}
              <progress aria-label="Рендер пакета" max={100} value={progress} aria-valuenow={progress} aria-valuemin={0} aria-valuemax={100} />
            </>
          )}
          {phase === 'finishing' && 'Поиск опубликованного пакета…'}
          {offline && ' Нет связи с сервером — повторяем проверку статуса.'}
          {phase === 'done' && 'Пакет опубликован.'}
        </div>
        {phase === 'done' && packageId && (
          <p>
            <Link className="button primary" to={`/packages/${encodeURIComponent(packageId)}`}>
              Открыть опубликованный пакет
            </Link>
          </p>
        )}
        {alert && (
          <div className="field-error" role="alert">
            {alert}{' '}
            {phase === 'failed' && jobId && (
              <button type="button" onClick={() => void retry()}>
                Повторить рендер
              </button>
            )}
          </div>
        )}

        <div className="actions">
          {phase !== 'done' && phase !== 'rendering' && phase !== 'finishing' && (
            <button type="button" className="primary" onClick={() => void submit()} disabled={!canSubmit}>
              Отрендерить и опубликовать
            </button>
          )}
          {phase === 'rendering' && (
            <button type="button" className="danger" onClick={() => void cancel()}>
              Отменить рендер
            </button>
          )}
          <button type="button" onClick={close} disabled={phase === 'saving' || phase === 'requesting'}>
            {phase === 'rendering' ? 'Скрыть (рендер продолжится)' : 'Закрыть'}
          </button>
        </div>
      </div>
    </div>
  )
}
