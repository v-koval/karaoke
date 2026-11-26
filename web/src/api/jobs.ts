import { apiFetch } from './client'
import { getProduction, type ProductionStatus } from './productions'

// Shapes mirror internal/jobs/model.go (Job) and the worker failure body.

export type JobStatus = 'queued' | 'leased' | 'succeeded' | 'failed' | 'cancelled'

export interface JobWarning {
  code: string
  message: string
}

export interface JobFailure {
  code: string
  message: string
  retryable?: boolean
}

export interface Job {
  id: string
  production_id: string
  revision_id: string | null
  kind: string
  status: JobStatus | string
  progress: number
  attempts: number
  max_attempts: number
  available_at: string
  lease_owner: string | null
  lease_expires_at: string | null
  heartbeat_at: string | null
  warnings: JobWarning[] | null
  error: JobFailure | null
  output: unknown
  created_at: string
  updated_at: string
  completed_at: string | null
}

/** What JobProgress renders: production status combined with its current job. */
export interface ProgressSnapshot {
  status: ProductionStatus | string
  progress: number
  job?: Job | null
  canRetry?: boolean
  canCancel?: boolean
  /** Every pipeline and render_package job, oldest first (stage history). */
  jobs?: Job[]
  /** The polled production's updated_at, to order it against other reads. */
  updatedAt?: string
}

export const PIPELINE_KINDS = ['ingest', 'separate', 'transcribe_lyrics', 'transcribe_score']
export const TRACKED_KINDS = new Set([...PIPELINE_KINDS, 'render_package'])

export const isActiveJob = (j: Job) => j.status === 'queued' || j.status === 'leased'

export async function listJobs(productionId: string, signal?: AbortSignal): Promise<Job[]> {
  const res = await apiFetch<{ items: Job[] }>(`/v1/jobs?production_id=${encodeURIComponent(productionId)}`, { signal })
  return res.items
}

export function cancelJob(id: string): Promise<Job> {
  return apiFetch<Job>(`/v1/jobs/${encodeURIComponent(id)}/cancel`, { method: 'POST' })
}

export function retryJob(id: string): Promise<Job> {
  return apiFetch<Job>(`/v1/jobs/${encodeURIComponent(id)}/retry`, { method: 'POST' })
}

/**
 * Loads the production and its jobs and picks the job that drives the
 * production status: the newest active pipeline/render_package job, else the
 * newest such job. Previews never change production status and are ignored.
 * Retry mirrors the server rules (jobs repository retry): a failed
 * render_package job, or the newest pipeline job of a failed production.
 */
export async function loadProgress(productionId: string, signal?: AbortSignal): Promise<ProgressSnapshot> {
  const [production, jobs] = await Promise.all([getProduction(productionId, signal), listJobs(productionId, signal)])
  const tracked = jobs.filter((j) => TRACKED_KINDS.has(j.kind)) // ordered by created_at
  const job = tracked.filter(isActiveJob).at(-1) ?? tracked.at(-1) ?? null
  const latestPipeline = tracked.filter((j) => PIPELINE_KINDS.includes(j.kind)).at(-1)

  const canRetry =
    !!job &&
    job.status === 'failed' &&
    (job.kind === 'render_package' || (production.status === 'failed' && latestPipeline?.id === job.id))
  const finished = production.status === 'needs_editing' || production.status === 'published'
  const progress = job && isActiveJob(job) ? job.progress : finished ? 100 : job?.progress ?? 0
  return {
    status: production.status, progress, job, canRetry, canCancel: !!job && isActiveJob(job), jobs: tracked,
    updatedAt: production.updated_at,
  }
}
