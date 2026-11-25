import { act, fireEvent, render, screen } from '@testing-library/react'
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
