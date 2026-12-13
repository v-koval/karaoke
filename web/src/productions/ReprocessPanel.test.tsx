import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { callsTo, json, stubFetch } from '../test/fetchRoutes'
import { ReprocessPanel } from './ReprocessPanel'

const P = '11111111-1111-4111-8111-111111111111'
const OPTIONS = { whisper_model: { default: 'medium', allowed: ['small', 'medium'] }, demucs_model: { default: 'htdemucs', allowed: ['htdemucs', 'htdemucs_6s'] },
  score_transcriber: { default: 'basic_pitch', allowed: ['basic_pitch', 'stem_ensemble'] } }
const POST = `POST /v1/productions/${P}/reprocess`

afterEach(() => vi.unstubAllGlobals())

describe('ReprocessPanel', () => {
  it('starts a reprocess with the chosen models and keeps lyrics by default', async () => {
    const started = vi.fn()
    const mock = stubFetch({ 'GET /v1/pipeline/options': { status: 200, body: OPTIONS },
      [POST]: { status: 202, body: { id: 'j1', kind: 'ingest', status: 'queued' } } })
    render(<ReprocessPanel productionId={P} onStarted={started} />)
    await userEvent.click(screen.getByRole('button', { name: 'Повторная обработка' }))
    await userEvent.selectOptions(await screen.findByLabelText('Разделение (Demucs)'), 'htdemucs_6s')
    await userEvent.selectOptions(screen.getByLabelText('Распознавание нот'), 'stem_ensemble')
    expect(screen.getByLabelText('Сохранить текущий текст')).toBeChecked()
    await userEvent.click(screen.getByRole('button', { name: 'Запустить' }))
    const [, init] = callsTo(mock, 'POST', `/v1/productions/${P}/reprocess`)[0]
    expect(JSON.parse(String(init?.body))).toEqual({ whisper_model: 'medium', demucs_model: 'htdemucs_6s', score_transcriber: 'stem_ensemble', keep_lyrics: true })
    expect(started).toHaveBeenCalled()
    expect(await screen.findByRole('status')).toHaveTextContent('Повторная обработка запущена')
  })

  it('selecting stem_ensemble switches separation to htdemucs_6s', async () => {
    stubFetch({ 'GET /v1/pipeline/options': { status: 200, body: OPTIONS } })
    render(<ReprocessPanel productionId={P} onStarted={() => {}} />)
    await userEvent.click(screen.getByRole('button', { name: 'Повторная обработка' }))
    await userEvent.selectOptions(await screen.findByLabelText('Распознавание нот'), 'stem_ensemble')
    expect(screen.getByLabelText('Разделение (Demucs)')).toHaveValue('htdemucs_6s')
  })

  it('keeps separation when htdemucs_6s is not allowed and shows the server explanation', async () => {
    const limited = { ...OPTIONS, demucs_model: { default: 'htdemucs', allowed: ['htdemucs'] } }
    stubFetch({ 'GET /v1/pipeline/options': { status: 200, body: limited },
      [POST]: { status: 422, body: { code: 'invalid_combination', message: 'x' } } })
    render(<ReprocessPanel productionId={P} onStarted={() => {}} />)
    await userEvent.click(screen.getByRole('button', { name: 'Повторная обработка' }))
    await userEvent.selectOptions(await screen.findByLabelText('Распознавание нот'), 'stem_ensemble')
    expect(screen.getByLabelText('Разделение (Demucs)')).toHaveValue('htdemucs')
    await userEvent.click(screen.getByRole('button', { name: 'Запустить' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Для распознавания по инструментам нужно разделение htdemucs_6s')
  })

  it('explains a busy production', async () => {
    stubFetch({ 'GET /v1/pipeline/options': { status: 200, body: OPTIONS },
      [POST]: { status: 409, body: { code: 'job_active', message: 'busy' } } })
    render(<ReprocessPanel productionId={P} onStarted={() => {}} />)
    await userEvent.click(screen.getByRole('button', { name: 'Повторная обработка' }))
    await userEvent.click(await screen.findByRole('button', { name: 'Запустить' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Уже идёт обработка — дождитесь её окончания')
  })

  it('shows a load failure and retries when re-opened', async () => {
    const mock = stubFetch({ 'GET /v1/pipeline/options': [{ status: 500, body: { code: 'internal', message: 'x' } }, { status: 200, body: OPTIONS }] })
    render(<ReprocessPanel productionId={P} onStarted={() => {}} />)
    const toggle = screen.getByRole('button', { name: 'Повторная обработка' })
    await userEvent.click(toggle)
    expect(await screen.findByRole('alert')).toHaveTextContent('Не удалось загрузить список моделей')
    await userEvent.click(toggle)
    await userEvent.click(toggle)
    expect(await screen.findByLabelText('Разделение (Demucs)')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).toBeNull()
    expect(callsTo(mock, 'GET', '/v1/pipeline/options')).toHaveLength(2)
  })

  it('disables the start button while the request is pending', async () => {
    let release: (r: Response) => void = () => {}
    const pending = new Promise<Response>((resolve) => (release = resolve))
    const mock = stubFetch({ 'GET /v1/pipeline/options': { status: 200, body: OPTIONS }, [POST]: () => pending })
    render(<ReprocessPanel productionId={P} onStarted={() => {}} />)
    await userEvent.click(screen.getByRole('button', { name: 'Повторная обработка' }))
    const start = await screen.findByRole('button', { name: 'Запустить' })
    await userEvent.click(start)
    expect(start).toBeDisabled()
    await userEvent.click(start)
    expect(callsTo(mock, 'POST', `/v1/productions/${P}/reprocess`)).toHaveLength(1)
    release(json(202, { id: 'j1', kind: 'ingest', status: 'queued' }))
    expect(await screen.findByText(/Повторная обработка запущена/)).toBeInTheDocument()
    expect(start).toBeEnabled()
  })

  it('wires aria-expanded and aria-controls', async () => {
    stubFetch({ 'GET /v1/pipeline/options': { status: 200, body: OPTIONS } })
    render(<ReprocessPanel productionId={P} onStarted={() => {}} />)
    const toggle = screen.getByRole('button', { name: 'Повторная обработка' })
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    expect(toggle).not.toHaveAttribute('aria-controls')
    await userEvent.click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    await screen.findByLabelText('Разделение (Demucs)')
    expect(document.getElementById(toggle.getAttribute('aria-controls')!)).toContainElement(screen.getByLabelText('Распознавание нот'))
  })

  it('aborts the options request on unmount', async () => {
    const mock = stubFetch({ 'GET /v1/pipeline/options': () => new Promise<Response>(() => {}) })
    const view = render(<ReprocessPanel productionId={P} onStarted={() => {}} />)
    await userEvent.click(screen.getByRole('button', { name: 'Повторная обработка' }))
    const signal = callsTo(mock, 'GET', '/v1/pipeline/options')[0][1]?.signal ?? undefined
    expect(signal?.aborted).toBe(false)
    view.unmount()
    expect(signal?.aborted).toBe(true)
  })

  it('shows loading text, and aria-controls only once the body is rendered', async () => {
    stubFetch({ 'GET /v1/pipeline/options': () => new Promise<Response>(() => {}) })
    render(<ReprocessPanel productionId={P} onStarted={() => {}} />)
    const toggle = screen.getByRole('button', { name: 'Повторная обработка' })
    await userEvent.click(toggle)
    expect(screen.getByText('Загрузка…')).toBeInTheDocument()
    expect(toggle).not.toHaveAttribute('aria-controls')
  })

  it('clears the error when the panel is closed', async () => {
    stubFetch({ 'GET /v1/pipeline/options': { status: 500, body: { code: 'internal', message: 'x' } } })
    render(<ReprocessPanel productionId={P} onStarted={() => {}} />)
    const toggle = screen.getByRole('button', { name: 'Повторная обработка' })
    await userEvent.click(toggle)
    await screen.findByRole('alert')
    await userEvent.click(toggle)
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('reconciles a stem_ensemble default with htdemucs_6s', async () => {
    const opts = { ...OPTIONS, score_transcriber: { default: 'stem_ensemble', allowed: ['basic_pitch', 'stem_ensemble'] } }
    stubFetch({ 'GET /v1/pipeline/options': { status: 200, body: opts } })
    render(<ReprocessPanel productionId={P} onStarted={() => {}} />)
    await userEvent.click(screen.getByRole('button', { name: 'Повторная обработка' }))
    expect(await screen.findByLabelText('Разделение (Demucs)')).toHaveValue('htdemucs_6s')
  })

  it('shows the recognized-text hint only while keeping lyrics, and the published hint only when published', async () => {
    stubFetch({ 'GET /v1/pipeline/options': { status: 200, body: OPTIONS } })
    const view = render(<ReprocessPanel productionId={P} onStarted={() => {}} />)
    await userEvent.click(screen.getByRole('button', { name: 'Повторная обработка' }))
    await screen.findByLabelText('Разделение (Demucs)')
    expect(screen.getByText(/Распознанный текст будет доступен/)).toBeInTheDocument()
    await userEvent.click(screen.getByLabelText('Сохранить текущий текст'))
    expect(screen.queryByText(/Распознанный текст будет доступен/)).toBeNull()
    expect(screen.queryByText(/Опубликованная версия останется доступной/)).toBeNull()
    view.rerender(<ReprocessPanel productionId={P} onStarted={() => {}} published />)
    expect(screen.getByText(/Опубликованная версия останется доступной/)).toBeInTheDocument()
  })

  it('is unavailable while a job is active', async () => {
    stubFetch({ 'GET /v1/pipeline/options': { status: 200, body: OPTIONS } })
    const view = render(<ReprocessPanel productionId={P} onStarted={() => {}} />)
    await userEvent.click(screen.getByRole('button', { name: 'Повторная обработка' }))
    await screen.findByLabelText('Разделение (Demucs)')
    view.rerender(<ReprocessPanel productionId={P} onStarted={() => {}} active />)
    expect(screen.getByRole('button', { name: 'Повторная обработка' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Запустить' })).toBeDisabled()
    expect(screen.getByText('Идёт обработка — повторный запуск станет доступен после её окончания.')).toBeInTheDocument()
    view.rerender(<ReprocessPanel productionId={P} onStarted={() => {}} />)
    expect(screen.getByRole('button', { name: 'Запустить' })).toBeEnabled()
    expect(screen.queryByText(/Идёт обработка/)).toBeNull()
  })
})
