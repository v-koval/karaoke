import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { useState } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { FakeXHR } from '../test/fakeXhr'
import { settle } from '../test/settle'
import { callsTo, stubFetch, type RouteReply } from '../test/fetchRoutes'
import { PRODUCTION } from './testFixtures'
import type { Visualizer } from './types'
import { VisualizerSettings } from './VisualizerSettings'

const COVER1 = '4d3c2b1a-0f9e-4d8c-9b7a-6f5e4d3c2b1a'
const COVER2 = '5e4d3c2b-1a0f-4e9d-8c7b-7a6f5e4d3c2b'
const COVERS = `GET /v1/productions/${PRODUCTION}/covers`
const cover = (id: string, n: number) => ({
  id, production_id: PRODUCTION, mime: 'image/png', size_bytes: 1234, sha256: String(n).repeat(64).slice(0, 64),
  width: 1200, height: 1200, created_at: '2026-11-26T10:00:00Z', url: `http://s3/cover${n}.png?sig=1`, expires_at: '',
})

const onChange = vi.fn<(v: Visualizer) => void>()

function Harness({ initial }: { initial: Visualizer }) {
  const [v, setV] = useState(initial)
  return (
    <>
      <VisualizerSettings
        productionId={PRODUCTION}
        title="Калинка"
        artist="Народная"
        visualizer={v}
        onChange={(next) => {
          onChange(next)
          setV(next)
        }}
      />
      <output data-testid="vis">{JSON.stringify(v)}</output>
    </>
  )
}

const base = (): Visualizer => ({ schema_version: 1, theme: 'dark', background: '#000000', foreground: '#FFFFFF', show_wave: true })
const current = (): Visualizer => JSON.parse(screen.getByTestId('vis').textContent!)

async function open(routes: Record<string, RouteReply | RouteReply[]> = {}, initial = base()) {
  const fetchMock = stubFetch({ [COVERS]: { status: 200, body: { items: [cover(COVER1, 1)] } }, ...routes })
  render(<Harness initial={initial} />)
  await settle()
  return fetchMock
}

function commit(label: string, value: string) {
  const input = screen.getByLabelText(label)
  fireEvent.change(input, { target: { value } })
  fireEvent.keyDown(input, { key: 'Enter' })
  return input
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'Date'] })
  onChange.mockClear()
  FakeXHR.reset()
  vi.stubGlobal('XMLHttpRequest', FakeXHR)
})
afterEach(() => {
  vi.useRealTimers()
})

describe('VisualizerSettings', () => {
  it('edits theme, colours and wave visibility', async () => {
    await open()
    fireEvent.click(screen.getByRole('radio', { name: 'Светлая' }))
    expect(current().theme).toBe('light')
    commit('Цвет фона (#RRGGBB)', '#FAFAFA')
    commit('Цвет текста (#RRGGBB)', '#112233')
    fireEvent.click(screen.getByRole('checkbox', { name: 'Показывать волну' }))
    expect(current()).toEqual({ schema_version: 1, theme: 'light', background: '#FAFAFA', foreground: '#112233', show_wave: false })
  })

  it('keeps an invalid colour visible with an error and does not apply it', async () => {
    await open()
    const input = commit('Цвет фона (#RRGGBB)', '#fff')
    expect(input).toHaveValue('#fff')
    expect(screen.getByRole('alert')).toHaveTextContent('Цвет в формате #RRGGBB')
    expect(onChange).not.toHaveBeenCalled()
  })

  it('previews the colours, title and cover', async () => {
    await open({}, { ...base(), cover_asset: COVER1, background: '#102030' })
    const preview = screen.getByRole('img', { name: /Предпросмотр оформления/ })
    expect(preview.style.background).toBe('rgb(16, 32, 48)')
    expect(preview).toHaveTextContent('Калинка')
    expect(preview.querySelector('img')?.getAttribute('src')).toBe('http://s3/cover1.png?sig=1')
    expect(document.querySelector('.generated-cover')).toBeNull()
    expect(screen.queryByText('Волна строится по звуку песни при сборке')).toBeNull()
  })

  it('previews the generated cover with gradient, title and artist when no cover is selected', async () => {
    await open({}, { ...base(), background: '#2b1055' })
    const generated = document.querySelector<HTMLElement>('.generated-cover')!
    expect(generated.style.getPropertyValue('--cover-from')).toBe('#2b1055')
    expect(generated.style.getPropertyValue('--cover-to')).toBe('#551051')
    expect(generated).toHaveTextContent('Калинка')
    expect(generated).toHaveTextContent('Народная')
    expect(generated).toHaveAttribute('aria-hidden', 'true')
    expect(screen.getByText('Волна строится по звуку песни при сборке')).toBeInTheDocument()
  })

  it('selects an uploaded cover or the generated default', async () => {
    await open()
    expect(screen.getByRole('radio', { name: /Сгенерированная обложка/ })).toBeChecked()
    fireEvent.click(screen.getByRole('radio', { name: /Обложка 1 · PNG · 1200×1200/ }))
    expect(current().cover_asset).toBe(COVER1)
    fireEvent.click(screen.getByRole('radio', { name: /Сгенерированная обложка/ }))
    expect(current()).not.toHaveProperty('cover_asset')
  })

  it('uploads a cover through a server ticket and selects the returned asset', async () => {
    const fetchMock = await open({
      [`POST /v1/productions/${PRODUCTION}/cover-upload`]: {
        status: 200,
        body: { production_id: PRODUCTION, key: `cover-uploads/${PRODUCTION}/t1`, method: 'PUT', url: 'http://s3/put', headers: { 'Content-Type': 'image/png' }, expires_at: '' },
      },
      [`POST /v1/productions/${PRODUCTION}/cover-complete`]: { status: 201, body: { cover: cover(COVER2, 2), created: true } },
      [COVERS]: [{ status: 200, body: { items: [cover(COVER1, 1)] } }, { status: 200, body: { items: [cover(COVER1, 1), cover(COVER2, 2)] } }],
    })
    const file = new File([new Uint8Array(100)], 'cover.png', { type: 'image/png' })
    fireEvent.change(screen.getByLabelText(/Загрузить обложку/), { target: { files: [file] } })
    await settle()
    const req = callsTo(fetchMock, 'POST', `/v1/productions/${PRODUCTION}/cover-upload`)
    expect(JSON.parse(String((req[0][1] as RequestInit).body))).toEqual({ content_type: 'image/png', size: 100 })
    const xhr = FakeXHR.last()
    expect(xhr.method).toBe('PUT')
    expect(xhr.url).toBe('http://s3/put')
    expect(xhr.headers).toEqual({ 'Content-Type': 'image/png' })
    act(() => xhr.respond(200))
    await settle()
    const done = callsTo(fetchMock, 'POST', `/v1/productions/${PRODUCTION}/cover-complete`)
    expect(JSON.parse(String((done[0][1] as RequestInit).body))).toEqual({ key: `cover-uploads/${PRODUCTION}/t1` })
    expect(current().cover_asset).toBe(COVER2)
    expect(screen.getByRole('radio', { name: /Обложка 2/ })).toBeChecked()
  })

  it('refuses other types and files over 10 MiB before uploading', async () => {
    const fetchMock = await open()
    fireEvent.change(screen.getByLabelText(/Загрузить обложку/), { target: { files: [new File(['x'], 'c.gif', { type: 'image/gif' })] } })
    expect(screen.getByRole('alert')).toHaveTextContent('Нужен файл JPEG или PNG')
    const big = new File(['x'], 'c.jpg', { type: 'image/jpeg' })
    Object.defineProperty(big, 'size', { value: 10 * 1024 * 1024 + 1 })
    fireEvent.change(screen.getByLabelText(/Загрузить обложку/), { target: { files: [big] } })
    expect(screen.getByRole('alert')).toHaveTextContent('не больше 10 МБ')
    await settle()
    expect(callsTo(fetchMock, 'POST', `/v1/productions/${PRODUCTION}/cover-upload`)).toHaveLength(0)
  })

  it('shows the server reason when the image is rejected', async () => {
    await open({
      [`POST /v1/productions/${PRODUCTION}/cover-upload`]: {
        status: 200, body: { production_id: PRODUCTION, key: 'k', method: 'PUT', url: 'http://s3/put', headers: {}, expires_at: '' },
      },
      [`POST /v1/productions/${PRODUCTION}/cover-complete`]: { status: 422, body: { code: 'invalid_image', message: 'The file is not a decodable JPEG or PNG image' } },
    })
    fireEvent.change(screen.getByLabelText(/Загрузить обложку/), { target: { files: [new File(['x'], 'c.png', { type: 'image/png' })] } })
    await settle()
    act(() => FakeXHR.last().respond(200))
    await settle()
    expect(screen.getByRole('alert')).toHaveTextContent('Файл не является корректным изображением JPEG или PNG')
    expect(onChange).not.toHaveBeenCalled()
  })
})

describe('found backgrounds and cover style', () => {
  const SOURCE = { source: 'openverse', title: 'Берёзы', credit: 'Иван · CC BY 2.0', license: 'by', landing_url: 'https://openverse.org/image/1' }
  const sourced = (id: string, n: number, source: Record<string, string> = SOURCE) => ({ ...cover(id, n), mime: 'image/jpeg', source })

  it('picking a found picture reloads the covers and selects it with the overlay style', async () => {
    const fetchMock = await open({
      'GET /v1/image-search/status': { status: 200, body: { enabled: true } },
      [`POST /v1/productions/${PRODUCTION}/background-search`]: {
        status: 200,
        body: { album: [], by_title: [{ token: 'tok1', source: 'openverse', thumbnail: 'data:image/jpeg;base64,AA', width: 800, height: 600, title: 'Берёзы', credit: 'Иван · CC BY 2.0', license: 'by', landing_url: '' }] },
      },
      [`POST /v1/productions/${PRODUCTION}/background-pick`]: { status: 201, body: { cover: sourced(COVER2, 2), created: true, source: SOURCE } },
      [COVERS]: [{ status: 200, body: { items: [cover(COVER1, 1)] } }, { status: 200, body: { items: [cover(COVER1, 1), sourced(COVER2, 2)] } }],
    })
    fireEvent.click(screen.getByRole('button', { name: 'Найти фон' }))
    await settle()
    fireEvent.click(screen.getByAltText('Берёзы — Openverse'))
    await settle()
    expect(current()).toMatchObject({ cover_asset: COVER2, cover_style: 'overlay' })
    expect(callsTo(fetchMock, 'GET', `/v1/productions/${PRODUCTION}/covers`)).toHaveLength(2)
    expect(screen.getByRole('radio', { name: /Обложка 2/ })).toBeChecked()
    expect(screen.getByRole('radio', { name: 'С графикой' })).toBeChecked()
  })

  const pickRoutes = (secondList: RouteReply) => ({
    'GET /v1/image-search/status': { status: 200, body: { enabled: true } },
    [`POST /v1/productions/${PRODUCTION}/background-search`]: {
      status: 200,
      body: { album: [], by_title: [{ token: 'tok1', source: 'openverse', thumbnail: 'data:image/jpeg;base64,AA', width: 800, height: 600, title: 'Берёзы', credit: '', license: 'by', landing_url: '' }] },
    },
    [`POST /v1/productions/${PRODUCTION}/background-pick`]: { status: 201, body: { cover: sourced(COVER2, 2), created: true, source: SOURCE } },
    [COVERS]: [{ status: 200, body: { items: [cover(COVER1, 1)] } }, secondList],
  })
  const reply = (items: unknown[]) => new Response(JSON.stringify({ items }), { status: 200, headers: { 'Content-Type': 'application/json' } })

  it('selects the picked cover only after the cover list is refreshed', async () => {
    let release: (r: Response) => void = () => {}
    const slow = new Promise<Response>((r) => (release = r))
    await open(pickRoutes(() => slow))
    fireEvent.click(screen.getByRole('button', { name: 'Найти фон' }))
    await settle()
    fireEvent.click(screen.getByAltText('Берёзы — Openverse'))
    await settle()
    expect(current()).not.toHaveProperty('cover_asset')
    expect(screen.queryByText(/недоступная для предпросмотра/)).toBeNull()
    expect(screen.getByText('Сохранение…')).toBeInTheDocument()
    release(reply([cover(COVER1, 1), sourced(COVER2, 2)]))
    await settle()
    expect(current()).toMatchObject({ cover_asset: COVER2, cover_style: 'overlay' })
    expect(screen.queryByText(/недоступная для предпросмотра/)).toBeNull()
    expect(screen.queryByText('Сохранение…')).toBeNull()
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Найти фон' }))
  })

  it('keeps an unrelated edit made while the pick was in flight', async () => {
    let release: (r: Response) => void = () => {}
    const slow = new Promise<Response>((r) => (release = r))
    await open(pickRoutes(() => slow))
    fireEvent.click(screen.getByRole('button', { name: 'Найти фон' }))
    await settle()
    fireEvent.click(screen.getByAltText('Берёзы — Openverse'))
    await settle()
    fireEvent.click(screen.getByRole('radio', { name: 'Светлая' }))
    release(reply([cover(COVER1, 1), sourced(COVER2, 2)]))
    await settle()
    expect(current()).toMatchObject({ theme: 'light', cover_asset: COVER2, cover_style: 'overlay' })
  })

  it('offers the style only with a selected cover and toggles cover_style', async () => {
    await open()
    expect(screen.queryByRole('group', { name: 'Изображение' })).toBeNull()
    fireEvent.click(screen.getByRole('radio', { name: /Обложка 1 · PNG/ }))
    const style = screen.getByRole('group', { name: 'Изображение' })
    expect(style).toBeInTheDocument()
    expect(screen.getByRole('radio', { name: 'Как есть' })).toBeChecked()
    fireEvent.click(screen.getByRole('radio', { name: 'С графикой' }))
    expect(current().cover_style).toBe('overlay')
    const preview = screen.getByRole('img', { name: /Предпросмотр оформления/ })
    expect(preview.querySelector('.overlay-cover-scrim')).not.toBeNull()
    expect(preview.querySelector('.overlay-cover')).toHaveTextContent('Калинка')
    expect(preview.querySelector('img')?.getAttribute('src')).toBe('http://s3/cover1.png?sig=1')
    fireEvent.click(screen.getByRole('radio', { name: 'Как есть' }))
    expect(current().cover_style ?? 'image').toBe('image')
    expect(preview.querySelector('.overlay-cover-scrim')).toBeNull()
    fireEvent.click(screen.getByRole('radio', { name: /Сгенерированная обложка/ }))
    expect(screen.queryByRole('group', { name: 'Изображение' })).toBeNull()
  })

  it('shows the source line and link for a found cover', async () => {
    await open({ [COVERS]: { status: 200, body: { items: [cover(COVER1, 1), sourced(COVER2, 2)] } } })
    const line = screen.getByText(/Openverse · Берёзы · Иван · CC BY 2\.0/)
    const link = within(line).getByRole('link', { name: 'Источник' })
    expect(link).toHaveAttribute('href', 'https://openverse.org/image/1')
    expect(link).toHaveAttribute('rel', 'noreferrer noopener')
    expect(link).toHaveAttribute('target', '_blank')
    expect(screen.getAllByRole('link')).toHaveLength(1)
  })

  it('omits the link unless the landing page is https', async () => {
    await open({
      [COVERS]: {
        status: 200,
        body: {
          items: [
            sourced(COVER1, 1, { ...SOURCE, title: 'Опасная', landing_url: 'javascript:alert(1)' }),
            sourced(COVER2, 2, { ...SOURCE, title: 'Простая', landing_url: 'http://example.org/x' }),
          ],
        },
      },
    })
    expect(screen.getByText(/Openverse · Опасная/)).toBeInTheDocument()
    expect(screen.getByText(/Openverse · Простая/)).toBeInTheDocument()
    expect(screen.queryByRole('link')).toBeNull()
  })

  it('accepts an upper-case HTTPS landing page', async () => {
    await open({ [COVERS]: { status: 200, body: { items: [sourced(COVER1, 1, { ...SOURCE, landing_url: 'HTTPS://openverse.org/image/2' })] } } })
    expect(screen.getByRole('link', { name: 'Источник' })).toHaveAttribute('href', 'HTTPS://openverse.org/image/2')
  })

  it('omits the link when the source has no landing page', async () => {
    await open({ [COVERS]: { status: 200, body: { items: [sourced(COVER1, 1, { source: 'deezer', title: 'Сингл', credit: '', license: '', landing_url: '' })] } } })
    expect(screen.getByText(/Deezer · Сингл/)).toBeInTheDocument()
    expect(screen.queryByRole('link')).toBeNull()
  })
})

describe('cover preview URL expiry', () => {
  const NOW = Date.parse('2026-11-26T12:00:00Z')
  const signed = (id: string, n: number, sig: number, ttlMs = 600_000) => ({
    ...cover(id, n), url: `http://s3/cover${n}.png?sig=${sig}`, expires_at: new Date(NOW + ttlMs).toISOString(),
  })
  const list = (...items: unknown[]) => ({ status: 200, body: { items } })
  const img = () => screen.getByRole('img', { name: /Предпросмотр оформления/ }).querySelector('img')!
  beforeEach(() => vi.setSystemTime(NOW))

  it('re-lists the covers a minute before the selected URL expires and keeps the selection', async () => {
    const fetchMock = await open({ [COVERS]: [list(signed(COVER1, 1, 1)), list(signed(COVER1, 1, 2))] }, { ...base(), cover_asset: COVER1 })
    expect(img().getAttribute('src')).toBe('http://s3/cover1.png?sig=1')
    await settle(538_000)
    expect(callsTo(fetchMock, 'GET', `/v1/productions/${PRODUCTION}/covers`)).toHaveLength(1)
    await settle(3_000)
    expect(callsTo(fetchMock, 'GET', `/v1/productions/${PRODUCTION}/covers`)).toHaveLength(2)
    expect(img().getAttribute('src')).toBe('http://s3/cover1.png?sig=2')
    expect(current().cover_asset).toBe(COVER1)
    expect(onChange).not.toHaveBeenCalled()
  })

  it('recovers a broken preview once by re-listing, then explains instead of looping', async () => {
    const fetchMock = await open(
      { [COVERS]: [list(signed(COVER1, 1, 1)), list(signed(COVER1, 1, 2)), list(signed(COVER1, 1, 3))] },
      { ...base(), cover_asset: COVER1 },
    )
    const calls = () => callsTo(fetchMock, 'GET', `/v1/productions/${PRODUCTION}/covers`).length
    fireEvent.error(img())
    await settle()
    expect(calls()).toBe(2)
    expect(img().getAttribute('src')).toBe('http://s3/cover1.png?sig=2')
    expect(screen.queryByText(/Не удалось показать обложку/)).toBeNull()
    fireEvent.error(img()) // the fresh URL fails too: the image itself is broken
    await settle()
    fireEvent.error(img())
    await settle(1_000)
    expect(calls()).toBe(2)
    expect(screen.getByText(/Не удалось показать обложку/)).toBeInTheDocument()
    expect(current().cover_asset).toBe(COVER1)
  })

  it('a successful image load re-arms the one-shot error recovery', async () => {
    const fetchMock = await open(
      { [COVERS]: [list(signed(COVER1, 1, 1)), list(signed(COVER1, 1, 2)), list(signed(COVER1, 1, 3))] },
      { ...base(), cover_asset: COVER1 },
    )
    fireEvent.error(img())
    await settle()
    fireEvent.load(img())
    fireEvent.error(img())
    await settle()
    expect(callsTo(fetchMock, 'GET', `/v1/productions/${PRODUCTION}/covers`)).toHaveLength(3)
    expect(img().getAttribute('src')).toBe('http://s3/cover1.png?sig=3')
  })

  it('a slow older re-list cannot replace a newer list that added the uploaded cover', async () => {
    let release: (r: Response) => void = () => {}
    const slow = new Promise<Response>((r) => (release = r))
    await open(
      {
        [`POST /v1/productions/${PRODUCTION}/cover-upload`]: {
          status: 200,
          body: { production_id: PRODUCTION, key: `cover-uploads/${PRODUCTION}/t1`, method: 'PUT', url: 'http://s3/put', headers: {}, expires_at: '' },
        },
        [`POST /v1/productions/${PRODUCTION}/cover-complete`]: { status: 201, body: { cover: signed(COVER2, 2, 1), created: true } },
        [COVERS]: [list(signed(COVER1, 1, 1)), () => slow, list(signed(COVER1, 1, 3), signed(COVER2, 2, 1))],
      },
      { ...base(), cover_asset: COVER1 },
    )
    fireEvent.error(img()) // starts the slow re-list
    await settle()
    fireEvent.change(screen.getByLabelText(/Загрузить обложку/), { target: { files: [new File(['x'], 'c.png', { type: 'image/png' })] } })
    await settle()
    act(() => FakeXHR.last().respond(200))
    await settle()
    expect(current().cover_asset).toBe(COVER2)
    release(new Response(JSON.stringify({ items: [signed(COVER1, 1, 2)] }), { status: 200, headers: { 'Content-Type': 'application/json' } }))
    await settle()
    expect(screen.getByRole('radio', { name: /Обложка 2/ })).toBeChecked()
    expect(img().getAttribute('src')).toBe('http://s3/cover2.png?sig=1')
    expect(screen.queryByText(/недоступная для предпросмотра/)).toBeNull()
  })

  it('stops the expiry refresh on unmount', async () => {
    const fetchMock = await open({ [COVERS]: [list(signed(COVER1, 1, 1)), list(signed(COVER1, 1, 2))] }, { ...base(), cover_asset: COVER1 })
    cleanup()
    await settle(700_000)
    expect(callsTo(fetchMock, 'GET', `/v1/productions/${PRODUCTION}/covers`)).toHaveLength(1)
  })

  it('does not schedule refreshes for covers without an expiry or when none is selected', async () => {
    const fetchMock = await open({ [COVERS]: [list(signed(COVER1, 1, 1))] })
    await settle(3_600_000)
    expect(callsTo(fetchMock, 'GET', `/v1/productions/${PRODUCTION}/covers`)).toHaveLength(1)
  })
})
