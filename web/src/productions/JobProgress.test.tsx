import { act, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '../api/client'
import type { Job } from '../api/jobs'
import { JobProgress } from './JobProgress'

function job(over: Partial<Job> = {}): Job {
  return {
    id: 'j1', production_id: 'p1', revision_id: null, kind: 'separate', status: 'leased', progress: 40,
    attempts: 1, max_attempts: 3, available_at: '2026-11-25T10:00:00Z', lease_owner: 'w1',
    lease_expires_at: null, heartbeat_at: null, warnings: null, error: null, output: null,
    created_at: '2026-11-25T10:00:00Z', updated_at: '2026-11-25T10:00:30Z', completed_at: null,
    ...over,
  }
}

const tick = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms))

describe('JobProgress', () => {
  beforeEach(() => vi.useFakeTimers())
  afterEach(() => vi.useRealTimers())

  it('lists every stage with its duration, attempts and warnings after processing', async () => {
    const stages: Job[] = [
      job({ id: 'a', kind: 'ingest', status: 'succeeded', progress: 100, created_at: '2026-11-25T10:00:00Z', completed_at: '2026-11-25T10:00:04Z' }),
      job({ id: 'b', kind: 'separate', status: 'succeeded', progress: 100, created_at: '2026-11-25T10:00:04Z', completed_at: '2026-11-25T10:01:09Z' }),
      job({ id: 'c', kind: 'transcribe_lyrics', status: 'succeeded', progress: 100, attempts: 2,
        warnings: [{ code: 'low_confidence', message: 'Низкая уверенность распознавания' }],
        created_at: '2026-11-25T10:01:09Z', completed_at: '2026-11-25T10:01:20Z' }),
      job({ id: 'd', kind: 'transcribe_score', status: 'succeeded', progress: 100, created_at: '2026-11-25T10:01:20Z', completed_at: '2026-11-25T10:03:00Z' }),
      job({ id: 'e', kind: 'render_preview', status: 'succeeded', progress: 100, created_at: '2026-11-25T10:04:00Z', completed_at: '2026-11-25T10:04:05Z' }),
    ]
    const load = vi.fn().mockResolvedValue({ status: 'needs_editing', progress: 100, job: stages[3], jobs: stages })
    render(<JobProgress productionId="p1" load={load} />)
    await tick(0)
    const table = screen.getByRole('table', { name: 'Этапы обработки' })
    const rows = Array.from(table.querySelectorAll('tbody tr')).map((r) => r.textContent)
    expect(rows).toHaveLength(4) // previews are not pipeline stages
    expect(rows[0]).toContain('проверка исходника')
    expect(rows[0]).toContain('0:04')
    expect(rows[1]).toContain('разделение на дорожки')
    expect(rows[1]).toContain('1:05')
    expect(rows[2]).toContain('распознавание текста')
    expect(rows[2]).toContain('0:11')
    expect(rows[2]).toContain('2 из 3')
    expect(rows[2]).toContain('Низкая уверенность распознавания')
    expect(rows[3]).toContain('распознавание нот')
    expect(rows[3]).toContain('1:40')
    expect(rows[3]).toContain('Готово')
  })

  it('shows no stage table before any job exists', async () => {
    const load = vi.fn().mockResolvedValue({ status: 'uploaded', progress: 0, job: null, jobs: [] })
    render(<JobProgress productionId="p1" load={load} />)
    await tick(0)
    expect(screen.queryByRole('table', { name: 'Этапы обработки' })).not.toBeInTheDocument()
  })

  it('stops polling when editing is required', async () => {
    const jobs = vi.fn()
      .mockResolvedValueOnce({ status: 'processing', progress: 40 })
      .mockResolvedValueOnce({ status: 'needs_editing', progress: 100 })
    render(<JobProgress productionId="p1" load={jobs} />)
    await tick(0)
    expect(screen.getByText('Обработка 40%')).toBeInTheDocument()
    await tick(2000)
    expect(screen.getByText('Требуется редактирование')).toBeInTheDocument()
    await tick(10000)
    expect(jobs).toHaveBeenCalledTimes(2)
    expect(jobs).toHaveBeenCalledWith('p1', expect.any(AbortSignal))
  })

  it('keeps polling every two seconds while processing or rendering', async () => {
    const load = vi.fn()
      .mockResolvedValueOnce({ status: 'processing', progress: 10 })
      .mockResolvedValueOnce({ status: 'rendering', progress: 20 })
      .mockResolvedValue({ status: 'rendering', progress: 30 })
    render(<JobProgress productionId="p1" load={load} />)
    await tick(0)
    await tick(1999)
    expect(load).toHaveBeenCalledTimes(1)
    await tick(1)
    expect(screen.getByText('Рендеринг 20%')).toBeInTheDocument()
    await tick(2000)
    expect(screen.getByText('Рендеринг 30%')).toBeInTheDocument()
    expect(load).toHaveBeenCalledTimes(3)
  })

  it.each([
    ['failed', 'Ошибка обработки'],
    ['cancelled', 'Отменено'],
    ['published', 'Опубликовано'],
  ])('does not poll in terminal state %s', async (status, label) => {
    const load = vi.fn().mockResolvedValue({ status, progress: 0 })
    render(<JobProgress productionId="p1" load={load} />)
    await tick(0)
    expect(screen.getByText(label)).toBeInTheDocument()
    await tick(10000)
    expect(load).toHaveBeenCalledTimes(1)
  })

  it('stops polling on unmount', async () => {
    const load = vi.fn().mockResolvedValue({ status: 'processing', progress: 5 })
    const view = render(<JobProgress productionId="p1" load={load} />)
    await tick(0)
    view.unmount()
    await tick(10000)
    expect(load).toHaveBeenCalledTimes(1)
  })

  it('shows stage, percent, attempt, elapsed time from timestamps and warnings', async () => {
    const load = vi.fn().mockResolvedValue({
      status: 'processing', progress: 40,
      job: job({ attempts: 2, updated_at: '2026-11-25T10:01:05Z', warnings: [{ code: 'clipping', message: 'Source is clipped' }] }),
    })
    render(<JobProgress productionId="p1" load={load} />)
    await tick(0)
    expect(screen.getByText('Обработка 40%')).toBeInTheDocument()
    expect(screen.getByText('Этап: разделение на дорожки')).toBeInTheDocument()
    expect(screen.getByText('Попытка 2 из 3')).toBeInTheDocument()
    expect(screen.getByText('Прошло 1:05')).toBeInTheDocument()
    expect(screen.getByText('Source is clipped')).toBeInTheDocument()
    expect(screen.getByRole('progressbar')).toHaveAttribute('aria-valuenow', '40')
  })

  it('shows the failure message and retries only when allowed', async () => {
    const failed = job({ status: 'failed', error: { code: 'decode_failed', message: 'Decoder crashed', retryable: false } })
    const load = vi.fn()
      .mockResolvedValueOnce({ status: 'failed', progress: 0, job: failed, canRetry: true })
      .mockResolvedValue({ status: 'processing', progress: 0, job: job({ status: 'queued', progress: 0 }) })
    const retry = vi.fn().mockResolvedValue(job({ status: 'queued' }))
    render(<JobProgress productionId="p1" load={load} actions={{ retry, cancel: vi.fn() }} />)
    await tick(0)
    expect(screen.getByText('Decoder crashed')).toBeInTheDocument()
    await act(async () => screen.getByRole('button', { name: 'Повторить' }).click())
    await tick(0)
    expect(retry).toHaveBeenCalledWith('j1')
    expect(screen.getByText('Обработка 0%')).toBeInTheDocument()
    await tick(2000)
    expect(load).toHaveBeenCalledTimes(3)
  })

  it('hides retry when it is not allowed', async () => {
    const load = vi.fn().mockResolvedValue({
      status: 'cancelled', progress: 0, canRetry: false,
      job: job({ status: 'failed', error: { code: 'x', message: 'boom' } }),
    })
    render(<JobProgress productionId="p1" load={load} />)
    await tick(0)
    expect(screen.queryByRole('button', { name: 'Повторить' })).not.toBeInTheDocument()
  })

  it('cancels an active job only after confirmation', async () => {
    vi.useRealTimers()
    const load = vi.fn()
      .mockResolvedValueOnce({ status: 'processing', progress: 40, job: job() })
      .mockResolvedValue({ status: 'cancelled', progress: 40, job: job({ status: 'cancelled' }) })
    const cancel = vi.fn().mockResolvedValue(job({ status: 'cancelled' }))
    const user = userEvent.setup()
    render(<JobProgress productionId="p1" load={load} actions={{ cancel, retry: vi.fn() }} />)

    await user.click(await screen.findByRole('button', { name: 'Отменить обработку' }))
    expect(screen.getByText('Отменить обработку? Текущий этап будет остановлен.')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Нет' }))
    expect(cancel).not.toHaveBeenCalled()

    await user.click(screen.getByRole('button', { name: 'Отменить обработку' }))
    await user.click(screen.getByRole('button', { name: 'Да, отменить' }))
    expect(cancel).toHaveBeenCalledWith('j1')
    expect(await screen.findByText('Отменено')).toBeInTheDocument()
  })

  it('keeps the last state and keeps polling while offline', async () => {
    const load = vi.fn()
      .mockResolvedValueOnce({ status: 'processing', progress: 40 })
      .mockRejectedValueOnce(new ApiError(0, 'network_error', 'offline'))
      .mockResolvedValue({ status: 'processing', progress: 60 })
    render(<JobProgress productionId="p1" load={load} />)
    await tick(0)
    await tick(2000)
    expect(screen.getByText('Обработка 40%')).toBeInTheDocument()
    expect(screen.getByRole('status', { name: 'Состояние связи' })).toHaveTextContent('Нет связи с сервером. Повторяем…')
    await tick(2000)
    expect(screen.getByText('Обработка 60%')).toBeInTheDocument()
    expect(screen.queryByText('Нет связи с сервером. Повторяем…')).not.toBeInTheDocument()
  })

  it.each([
    [403, 'forbidden', 'Нет доступа к этой постановке.'],
    [404, 'not_found', 'Постановка не найдена.'],
  ])('stops polling on %i without losing the last state', async (status, code, message) => {
    const load = vi.fn()
      .mockResolvedValueOnce({ status: 'processing', progress: 40 })
      .mockRejectedValue(new ApiError(status, code, 'x'))
    render(<JobProgress productionId="p1" load={load} />)
    await tick(0)
    await tick(2000)
    expect(screen.getByText('Обработка 40%')).toBeInTheDocument()
    expect(screen.getByText(message)).toBeInTheDocument()
    await tick(10000)
    expect(load).toHaveBeenCalledTimes(2)
  })

  it('reports 401 to the auth layer and stops polling', async () => {
    const onUnauthorized = vi.fn()
    const load = vi.fn().mockRejectedValue(new ApiError(401, 'unauthenticated', 'x'))
    render(<JobProgress productionId="p1" load={load} onUnauthorized={onUnauthorized} />)
    await tick(0)
    await tick(10000)
    expect(onUnauthorized).toHaveBeenCalledTimes(1)
    expect(load).toHaveBeenCalledTimes(1)
  })
})
