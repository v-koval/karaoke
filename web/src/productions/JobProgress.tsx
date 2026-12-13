import { useEffect, useRef, useState } from 'react'
import { ApiError, isAbort } from '../api/client'
import { cancelJob, isActiveJob, loadProgress, PIPELINE_KINDS, retryJob, TRACKED_KINDS, type Job, type ProgressSnapshot } from '../api/jobs'
import { useOptionalAuth } from '../auth/AuthProvider'
import { formatElapsed, JOB_STATUS_LABELS, STAGE_LABELS, statusLabel } from './labels'

export const POLL_INTERVAL_MS = 2000

export interface JobActions {
  cancel(jobId: string): Promise<unknown>
  retry(jobId: string): Promise<unknown>
}

interface Props {
  productionId: string
  load?: (productionId: string, signal: AbortSignal) => Promise<ProgressSnapshot>
  actions?: JobActions
  /** Called on 401; defaults to the AuthProvider's session expiry. */
  onUnauthorized?: () => void
  /** Called with every polled production status (e.g. to offer the editor once processing ends). */
  onStatus?: (status: string, updatedAt?: string, reprocessFailed?: boolean, active?: boolean) => void
}

type Problem = 'offline' | 'server' | 'forbidden' | 'not_found' | null

const PROBLEM_TEXT: Record<Exclude<Problem, null>, string> = {
  offline: 'Нет связи с сервером. Повторяем…',
  server: 'Сервер временно недоступен. Повторяем…',
  forbidden: 'Нет доступа к этой постановке.',
  not_found: 'Постановка не найдена.',
}

const defaultActions: JobActions = { cancel: cancelJob, retry: retryJob }

/** Polls only while the production is being processed or rendered. */
function isPolling(s: ProgressSnapshot): boolean {
  return s.status === 'processing' || s.status === 'rendering' || (!!s.job && isActiveJob(s.job))
}

/** A failed pipeline job on a production with a current revision (needs_editing or published): a failed reprocess that left the current version in place. */
export function isFailedReprocess(s: ProgressSnapshot): boolean {
  return (s.status === 'needs_editing' || s.status === 'published') && s.job?.status === 'failed' && PIPELINE_KINDS.includes(s.job.kind)
}

function actionErrorText(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.status === 409) return 'Действие недоступно: состояние задачи изменилось.'
    if (err.status === 403) return 'Недостаточно прав для этого действия.'
    if (err.status === 0) return 'Нет связи с сервером.'
  }
  return 'Не удалось выполнить действие. Повторите попытку.'
}

export function JobProgress({ productionId, load = loadProgress, actions = defaultActions, onUnauthorized, onStatus }: Props) {
  const auth = useOptionalAuth()
  const unauthorized = useRef<() => void>(() => {})
  unauthorized.current = onUnauthorized ?? auth?.expire ?? (() => {})
  const statusCallback = useRef(onStatus)
  statusCallback.current = onStatus

  const [snap, setSnap] = useState<ProgressSnapshot | null>(null)
  const [problem, setProblem] = useState<Problem>(null)
  const [reload, setReload] = useState(0)
  const [confirming, setConfirming] = useState(false)
  const [busy, setBusy] = useState(false)
  const [actionError, setActionError] = useState<string | null>(null)

  useEffect(() => {
    const ctrl = new AbortController()
    let timer: ReturnType<typeof setTimeout> | undefined
    let stopped = false
    const poll = async () => {
      try {
        const next = await load(productionId, ctrl.signal)
        if (stopped) return
        setSnap(next)
        setProblem(null)
        statusCallback.current?.(next.status, next.updatedAt, isFailedReprocess(next), !!next.job && isActiveJob(next.job))
        if (isPolling(next)) timer = setTimeout(poll, POLL_INTERVAL_MS)
      } catch (err) {
        if (stopped || isAbort(err)) return
        const status = err instanceof ApiError ? err.status : -1
        if (status === 401) {
          unauthorized.current()
          return
        }
        if (status === 403 || status === 404) {
          setProblem(status === 403 ? 'forbidden' : 'not_found')
          return
        }
        // Offline or transient server trouble: keep the last state and retry.
        setProblem(status === 0 ? 'offline' : 'server')
        timer = setTimeout(poll, POLL_INTERVAL_MS)
      }
    }
    void poll()
    return () => {
      stopped = true
      ctrl.abort()
      clearTimeout(timer)
    }
  }, [productionId, load, reload])

  const run = async (fn: (id: string) => Promise<unknown>, job: Job) => {
    setBusy(true)
    setActionError(null)
    setConfirming(false)
    try {
      await fn(job.id)
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) {
        unauthorized.current()
        return
      }
      setActionError(actionErrorText(err))
    } finally {
      setBusy(false)
      setReload((n) => n + 1)
    }
  }

  const job = snap?.job ?? null
  const canCancel = snap ? (snap.canCancel ?? (!!job && isActiveJob(job))) : false
  const elapsed = job ? formatElapsed(job.created_at, job.completed_at ?? job.updated_at) : null
  const warnings = Array.isArray(job?.warnings) ? job!.warnings : []
  const reprocessFailed = !!snap && isFailedReprocess(snap)
  const stages = (snap?.jobs ?? []).filter((j) => TRACKED_KINDS.has(j.kind))

  return (
    <section className="job-progress" aria-labelledby="job-progress-title">
      <h2 id="job-progress-title" className="visually-hidden">
        Ход обработки
      </h2>
      {!snap && !problem && <p className="muted">Загрузка состояния…</p>}
      {snap && (
        <>
          {reprocessFailed ? (
            <p className="job-status status-failed">
              {snap.status === 'published' ? 'Опубликовано · повторная обработка не удалась, текущая версия сохранена' : 'Повторная обработка не удалась, текущая версия сохранена'}
            </p>
          ) : (
            <>
              <p className={`job-status status-${snap.status}`}>{statusLabel(snap.status, snap.progress)}</p>
              <div
                className="progress"
                role="progressbar"
                aria-label="Прогресс этапа"
                aria-valuemin={0}
                aria-valuemax={100}
                aria-valuenow={snap.progress}
              >
                <div className="progress-fill" style={{ width: `${Math.max(0, Math.min(100, snap.progress))}%` }} />
              </div>
            </>
          )}
          {job && (
            <ul className="job-facts">
              <li>Этап: {STAGE_LABELS[job.kind] ?? job.kind}</li>
              <li>
                Попытка {job.attempts} из {job.max_attempts}
              </li>
              {elapsed && <li>Прошло {elapsed}</li>}
            </ul>
          )}
          {job?.status === 'failed' && job.error && (
            <div className="job-error">
              <p>
                <strong>Этап завершился ошибкой.</strong> Причина:
              </p>
              <p>
                <span>{job.error.message}</span> <code className="muted">({job.error.code})</code>
              </p>
            </div>
          )}
          {warnings.length > 0 && (
            <div className="job-warnings">
              <h3>Предупреждения</h3>
              <ul>
                {warnings.map((w, i) => (
                  <li key={`${w.code}-${i}`}>{w.message}</li>
                ))}
              </ul>
            </div>
          )}
          {stages.length > 0 && (
            <div className="table-scroll">
              <table className="job-stages" aria-label="Этапы обработки">
                <thead>
                  <tr>
                    <th scope="col">Этап</th>
                    <th scope="col">Состояние</th>
                    <th scope="col">Время</th>
                    <th scope="col">Попытки</th>
                    <th scope="col">Предупреждения</th>
                  </tr>
                </thead>
                <tbody>
                  {stages.map((s) => (
                    <tr key={s.id}>
                      <td>{STAGE_LABELS[s.kind] ?? s.kind}</td>
                      <td>{JOB_STATUS_LABELS[s.status] ?? s.status}</td>
                      <td>{formatElapsed(s.created_at, s.completed_at ?? s.updated_at) ?? '—'}</td>
                      <td>
                        {s.attempts} из {s.max_attempts}
                      </td>
                      <td>{Array.isArray(s.warnings) && s.warnings.length > 0 ? s.warnings.map((w) => w.message).join('; ') : '—'}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          <div className="actions">
            {job && snap.canRetry && (
              <button type="button" disabled={busy} onClick={() => void run(actions.retry, job)}>
                Повторить
              </button>
            )}
            {job && canCancel && !confirming && (
              <button type="button" className="danger" disabled={busy} onClick={() => setConfirming(true)}>
                Отменить обработку
              </button>
            )}
          </div>
          {job && confirming && (
            <div className="confirm" role="group" aria-label="Подтверждение отмены">
              <p>Отменить обработку? Текущий этап будет остановлен.</p>
              <button type="button" className="danger" disabled={busy} onClick={() => void run(actions.cancel, job)}>
                Да, отменить
              </button>
              <button type="button" onClick={() => setConfirming(false)} autoFocus>
                Нет
              </button>
            </div>
          )}
        </>
      )}
      {actionError && <p role="alert">{actionError}</p>}
      <p role="status" aria-label="Состояние связи" className="connection">
        {problem ? PROBLEM_TEXT[problem] : ''}
      </p>
    </section>
  )
}
