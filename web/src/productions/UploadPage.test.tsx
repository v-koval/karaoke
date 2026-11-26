import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { FakeXHR } from '../test/fakeXhr'
import { callsTo, stubFetch, type RouteReply } from '../test/fetchRoutes'
import { UploadPage } from './UploadPage'

const production = {
  id: 'p1', title: 'Песня', artist: 'Группа', language: 'ru', status: 'uploaded', created_by: 'u1',
  source_id: null, created_at: '2026-11-25T10:00:00Z', updated_at: '2026-11-25T10:00:00Z',
}
const ticket = {
  production_id: 'p1', key: 'sources/p1/up1', method: 'PUT', url: 'http://s3.local/b/sources/p1/up1?sig=1',
  headers: { 'Content-Type': 'audio/mpeg', 'Content-Length': '4' }, expires_at: '2026-11-25T10:05:00Z',
}

function renderUpload() {
  return render(
    <MemoryRouter initialEntries={['/productions/new']}>
      <Routes>
        <Route path="/productions/new" element={<UploadPage />} />
        <Route path="/productions/:id" element={<p>Страница постановки</p>} />
      </Routes>
    </MemoryRouter>,
  )
}

function routes(overrides: Record<string, RouteReply> = {}) {
  return stubFetch({
    'POST /v1/productions': { status: 201, body: production },
    'POST /v1/productions/p1/source-upload': { status: 200, body: ticket },
    'POST /v1/productions/p1/source-complete': { status: 201, body: { created: true, job: { id: 'j1' }, source: { id: 's1' } } },
    ...overrides,
  })
}

async function fill(user: ReturnType<typeof userEvent.setup>, file = new File(['abcd'], 'song.mp3', { type: 'audio/mpeg' })) {
  await user.type(screen.getByLabelText('Название'), 'Песня')
  await user.type(screen.getByLabelText('Исполнитель'), 'Группа')
  await user.selectOptions(screen.getByLabelText('Язык'), 'ru')
  await user.upload(screen.getByLabelText('Файл исходника'), file)
}

describe('UploadPage', () => {
  beforeEach(() => {
    FakeXHR.reset()
    vi.stubGlobal('XMLHttpRequest', FakeXHR)
    document.cookie = 'karaoke_csrf=c1; path=/'
  })

  it('creates the production, uploads directly with progress, completes and opens it', async () => {
    const fetchMock = routes()
    const user = userEvent.setup()
    renderUpload()
    await fill(user)
    await user.click(screen.getByRole('button', { name: 'Загрузить' }))

    await waitFor(() => expect(FakeXHR.instances).toHaveLength(1))
    const xhr = FakeXHR.last()
    expect(xhr.method).toBe('PUT')
    expect(xhr.url).toBe(ticket.url)
    expect(xhr.headers).toEqual({ 'Content-Type': 'audio/mpeg' })
    expect(screen.getByRole('button', { name: 'Загрузить' })).toBeDisabled()

    act(() => xhr.progress(2, 4))
    expect(screen.getByText('Загрузка файла: 50%')).toBeInTheDocument()
    expect(screen.getByRole('progressbar')).toHaveAttribute('aria-valuenow', '50')
    act(() => xhr.respond(200))

    expect(await screen.findByText('Страница постановки')).toBeInTheDocument()
    const create = callsTo(fetchMock, 'POST', '/v1/productions')[0][1]!
    expect(JSON.parse(String(create.body))).toEqual({ id: expect.stringMatching(/^[0-9a-f-]{36}$/), title: 'Песня', artist: 'Группа', language: 'ru' })
    expect(new Headers(create.headers).get('X-CSRF-Token')).toBe('c1')
    const req = callsTo(fetchMock, 'POST', '/v1/productions/p1/source-upload')[0][1]!
    expect(JSON.parse(String(req.body))).toEqual({ filename: 'song.mp3', content_type: 'audio/mpeg', size: 4 })
    const complete = callsTo(fetchMock, 'POST', '/v1/productions/p1/source-complete')[0][1]!
    expect(JSON.parse(String(complete.body))).toEqual({ key: 'sources/p1/up1' })
  })

  it('uses application/octet-stream when the browser does not know the type', async () => {
    const fetchMock = routes()
    const user = userEvent.setup()
    renderUpload()
    await fill(user, new File(['ab'], 'take.FLAC', { type: '' }))
    await user.click(screen.getByRole('button', { name: 'Загрузить' }))
    await waitFor(() => expect(callsTo(fetchMock, 'POST', '/v1/productions/p1/source-upload')).toHaveLength(1))
    const req = callsTo(fetchMock, 'POST', '/v1/productions/p1/source-upload')[0][1]!
    expect(JSON.parse(String(req.body))).toMatchObject({ content_type: 'application/octet-stream' })
  })

  it('validates required fields and extension before calling the server', async () => {
    const fetchMock = routes()
    const user = userEvent.setup({ applyAccept: false })
    renderUpload()
    await user.upload(screen.getByLabelText('Файл исходника'), new File(['x'], 'notes.txt', { type: 'text/plain' }))
    await user.click(screen.getByRole('button', { name: 'Загрузить' }))
    expect(screen.getByText('Укажите название.')).toBeInTheDocument()
    expect(screen.getByText(/Недопустимый формат файла/)).toBeInTheDocument()
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('maps a 413 from the server to a size message', async () => {
    routes({ 'POST /v1/productions/p1/source-upload': { status: 413, body: { code: 'too_large', message: 'Source file exceeds the maximum size' } } })
    const user = userEvent.setup()
    renderUpload()
    await fill(user)
    await user.click(screen.getByRole('button', { name: 'Загрузить' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Файл слишком большой для загрузки.')
    expect(FakeXHR.instances).toHaveLength(0)
    expect(screen.getByRole('button', { name: 'Загрузить' })).toBeEnabled()
  })

  it('maps a 422 from the server to a readable validation message', async () => {
    routes({ 'POST /v1/productions': { status: 422, body: { code: 'validation_failed', message: 'language must be ru or en' } } })
    const user = userEvent.setup()
    renderUpload()
    await fill(user)
    await user.click(screen.getByRole('button', { name: 'Загрузить' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Сервер отклонил данные. Проверьте название, исполнителя и язык.')
  })

  it('can abort an upload in progress without completing it', async () => {
    const fetchMock = routes()
    const user = userEvent.setup()
    renderUpload()
    await fill(user)
    await user.click(screen.getByRole('button', { name: 'Загрузить' }))
    await waitFor(() => expect(FakeXHR.instances).toHaveLength(1))
    await user.click(screen.getByRole('button', { name: 'Отменить загрузку' }))

    expect(FakeXHR.last().aborted).toBe(true)
    expect(await screen.findByText('Загрузка отменена.')).toBeInTheDocument()
    expect(callsTo(fetchMock, 'POST', '/v1/productions/p1/source-complete')).toHaveLength(0)
    expect(screen.getByRole('button', { name: 'Загрузить' })).toBeEnabled()
  })

  it('reuses the created production when the upload is retried', async () => {
    const fetchMock = routes()
    const user = userEvent.setup()
    renderUpload()
    await fill(user)
    await user.click(screen.getByRole('button', { name: 'Загрузить' }))
    await waitFor(() => expect(FakeXHR.instances).toHaveLength(1))
    act(() => FakeXHR.last().respond(403))
    expect(await screen.findByRole('alert')).toHaveTextContent('Хранилище отклонило файл.')

    await user.click(screen.getByRole('button', { name: 'Загрузить' }))
    await waitFor(() => expect(FakeXHR.instances).toHaveLength(2))
    expect(callsTo(fetchMock, 'POST', '/v1/productions')).toHaveLength(1)
  })

  it('retries a create whose response was lost with the same production id (no duplicate)', async () => {
    const fetchMock = routes({
      'POST /v1/productions': [
        () => Promise.reject(new TypeError('Failed to fetch')), // the server may have created it
        { status: 201, body: production },
      ] as unknown as RouteReply,
    })
    const user = userEvent.setup()
    renderUpload()
    await fill(user)
    await user.click(screen.getByRole('button', { name: 'Загрузить' }))
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Загрузить' }))
    await waitFor(() => expect(FakeXHR.instances).toHaveLength(1))
    const creates = callsTo(fetchMock, 'POST', '/v1/productions').map(([, init]) => JSON.parse(String(init?.body)))
    expect(creates).toHaveLength(2)
    expect(creates[0].id).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/)
    expect(creates[1]).toEqual(creates[0])
  })

  it('explains when the attempt id is already used with other metadata', async () => {
    routes({
      'POST /v1/productions': [
        () => Promise.reject(new TypeError('Failed to fetch')),
        { status: 409, body: { code: 'production_id_in_use', message: 'x' } },
      ] as unknown as RouteReply,
    })
    const user = userEvent.setup()
    renderUpload()
    await fill(user)
    await user.click(screen.getByRole('button', { name: 'Загрузить' }))
    await screen.findByRole('alert')
    await user.type(screen.getByLabelText('Название'), ' 2')
    await user.click(screen.getByRole('button', { name: 'Загрузить' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Постановка из этой попытки уже создана с другими данными')
  })
})
