import { fireEvent, render, screen, within } from '@testing-library/react'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { routes } from '../App'
import { packageDownloadUrl, packageFileUrl, publishedPackageId } from '../api/packages'
import { callsTo, stubFetch, type RouteReply } from '../test/fetchRoutes'
import { settle } from '../test/settle'

const P1 = '5b7d0a52-0c2e-4c8f-9d3a-1f2e3d4c5b6a'
const P2 = '6c8e1b63-1d3f-4d9a-8e4b-2a3f4e5d6c7b'
const P3 = '7d9f2c74-2e4a-4eab-9f5c-3b4a5f6e7d8c'
const P4 = '8eaf3d85-3f5b-4fbc-8a6d-4c5b6a7f8e9d'
const P5 = '9fb04e96-4a6c-4acd-9b7e-5d6c7b8a9fae'
const PKG3 = '9e8d7c6b-5a49-4837-8c6d-5e4f3a2b1c0d'
const PKG4 = 'af9e8d7c-6b5a-4948-9d7e-6f5a4b3c2d1e'
const PKG1 = '7c6b5a49-3827-4615-8a4b-3c2d1e0f9a8b'
const PKG2 = '8d7c6b5a-4938-4726-9b5c-4d3e2f1a0b9c'

const production = (id: string, title: string, status: string, artist = '') => ({
  id, title, artist, language: 'ru', status, created_by: 'u1', source_id: null,
  created_at: '2026-11-25T10:00:00Z', updated_at: '2026-11-25T10:00:00Z',
})
const pkg = (
  id: string,
  productionId: string,
  version: number,
  durationMs: number,
  createdAt: string,
  accompanimentMode: 'synth' | 'demucs_no_vocals' = 'synth',
) => ({
  id, production_id: productionId, revision_id: '0e1d2c3b-4a59-4687-9a8b-7c6d5e4f3a21', version, render_config_hash: 'h',
  accompaniment_mode: accompanimentMode,
  ...(accompanimentMode === 'synth' ? { soundfont_id: '6a7b8c9d-0e1f-4a2b-8c3d-4e5f6a7b8c9d' } : {}),
  duration_ms: durationMs, created_by: 'u1', created_at: createdAt,
})

function openPage(extra: Record<string, RouteReply | RouteReply[]> = {}) {
  const fetchMock = stubFetch({
    'GET /v1/auth/me': { status: 200, body: { id: 'u1', email: 'e@example.com', role: 'editor' } },
    'GET /v1/productions': {
      status: 200,
      body: {
        items: [
          production(P1, 'Калинка', 'published', 'Народная'),
          production(P2, 'Катюша', 'needs_editing'),
          // Re-processing a new source or a failed run never removes published packages.
          production(P3, 'Ремикс', 'processing'),
          production(P4, 'Сбой', 'failed'),
          production(P5, 'Новая', 'uploaded'),
        ],
      },
    },
    [`GET /v1/productions/${P1}/packages`]: { status: 200, body: { items: [pkg(PKG1, P1, 1, 5000, '2026-11-25T11:00:00Z'), pkg(PKG2, P1, 2, 125000, '2026-11-26T11:00:00Z')] } },
    [`GET /v1/productions/${P2}/packages`]: { status: 200, body: { items: [] } },
    [`GET /v1/productions/${P3}/packages`]: { status: 200, body: { items: [pkg(PKG3, P3, 1, 60000, '2026-11-20T11:00:00Z', 'demucs_no_vocals')] } },
    [`GET /v1/productions/${P4}/packages`]: { status: 200, body: { items: [pkg(PKG4, P4, 3, 61000, '2026-11-19T11:00:00Z')] } },
    [`GET /v1/productions/${P5}/packages`]: { status: 200, body: { items: [] } },
    ...extra,
  })
  const router = createMemoryRouter(routes, { initialEntries: ['/packages'] })
  render(<RouterProvider router={router} />)
  return { fetchMock, router }
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'Date'] })
})
afterEach(() => {
  vi.useRealTimers()
})

describe('package API helpers', () => {
  it('builds package file and download URLs without the source URL', () => {
    expect(packageFileUrl(PKG1, 'video/final.mp4')).toBe(`/v1/packages/${PKG1}/files/video/final.mp4`)
    expect(packageFileUrl(PKG1, 'lyrics/words.json')).toBe(`/v1/packages/${PKG1}/files/lyrics/words.json`)
    expect(packageFileUrl(PKG1, 'a b/c#.json')).toBe(`/v1/packages/${PKG1}/files/a%20b/c%23.json`)
    expect(packageDownloadUrl(PKG1)).toBe(`/v1/packages/${PKG1}/download`)
  })

  it('reads the published package id from a render job output', () => {
    expect(publishedPackageId({ output: { published_package_id: PKG1 } })).toBe(PKG1)
    expect(publishedPackageId({ output: null })).toBeNull()
    expect(publishedPackageId({ output: { published_package_id: 5 } })).toBeNull()
  })
})

describe('PackagesPage', () => {
  it('lists the packages of every listed production, whatever its status, newest first', async () => {
    const { fetchMock } = openPage()
    await settle()
    expect(screen.getByRole('heading', { name: 'Опубликованные пакеты' })).toBeInTheDocument()
    const items = screen.getAllByRole('listitem')
    expect(items).toHaveLength(4)
    expect(within(items[0]).getByRole('link', { name: /Калинка/ })).toHaveAttribute('href', `/packages/${PKG2}`)
    expect(items[0]).toHaveTextContent('Народная')
    expect(items[0]).toHaveTextContent('Версия 2')
    expect(items[0]).toHaveTextContent('2:05')
    expect(within(items[1]).getByRole('link', { name: /Калинка/ })).toHaveAttribute('href', `/packages/${PKG1}`)
    expect(items[1]).toHaveTextContent('0:05')
    expect(items[1].querySelector('time')).toHaveAttribute('dateTime', '2026-11-25T11:00:00Z')
    // Packages are immutable: those of a production now processing or failed stay listed.
    expect(within(items[2]).getByRole('link', { name: /Ремикс/ })).toHaveAttribute('href', `/packages/${PKG3}`)
    expect(within(items[3]).getByRole('link', { name: /Сбой/ })).toHaveAttribute('href', `/packages/${PKG4}`)
    expect(items[3]).toHaveTextContent('Версия 3')
    for (const id of [P1, P2, P3, P4, P5]) expect(callsTo(fetchMock, 'GET', `/v1/productions/${id}/packages`)).toHaveLength(1)
    expect(screen.queryByRole('searchbox')).toBeNull()
  })

  it('labels both API accompaniment modes without inferring them from package versions', async () => {
    openPage()
    await settle()
    const items = screen.getAllByRole('listitem')

    // Version is an immutable per-production sequence, not a manifest/mode discriminator.
    expect(items[0]).toHaveTextContent('Версия 2')
    expect(within(items[0]).getByText('Фонограмма')).toBeInTheDocument()
    expect(within(items[0]).getByText('Синтез', { exact: true })).toBeInTheDocument()
    expect(items[2]).toHaveTextContent('Версия 1')
    expect(within(items[2]).getByText('Фонограмма')).toBeInTheDocument()
    expect(within(items[2]).getByText('Оригинал без вокала', { exact: true })).toBeInTheDocument()
  })

  it('is reachable from the shell navigation', async () => {
    const { router } = openPage()
    await settle()
    expect(within(screen.getByRole('navigation', { name: 'Основная навигация' })).getByRole('link', { name: 'Пакеты' })).toHaveAttribute('href', '/packages')
    expect(router.state.location.pathname).toBe('/packages')
  })

  it('shows loading until every production is listed', async () => {
    openPage({ [`GET /v1/productions/${P2}/packages`]: () => new Promise<Response>(() => {}) })
    await settle()
    expect(screen.getByRole('status')).toHaveTextContent('Загрузка')
  })

  it('shows an empty state', async () => {
    const none = { status: 200, body: { items: [] } }
    openPage({
      [`GET /v1/productions/${P1}/packages`]: none,
      [`GET /v1/productions/${P3}/packages`]: none,
      [`GET /v1/productions/${P4}/packages`]: none,
    })
    await settle()
    expect(screen.getByText('Опубликованных пакетов пока нет.')).toBeInTheDocument()
  })

  it('shows an error and retries', async () => {
    openPage({
      [`GET /v1/productions/${P1}/packages`]: [{ status: 500, body: { code: 'internal_error', message: 'x' } }, { status: 200, body: { items: [] } }],
      [`GET /v1/productions/${P3}/packages`]: { status: 200, body: { items: [] } },
      [`GET /v1/productions/${P4}/packages`]: { status: 200, body: { items: [] } },
    })
    await settle()
    expect(screen.getByRole('alert')).toHaveTextContent('Не удалось загрузить пакеты')
    fireEvent.click(screen.getByRole('button', { name: 'Повторить' }))
    await settle()
    expect(screen.getByText('Опубликованных пакетов пока нет.')).toBeInTheDocument()
  })

  it('skips a production removed while listing', async () => {
    openPage({ [`GET /v1/productions/${P2}/packages`]: { status: 404, body: { code: 'not_found', message: 'x' } } })
    await settle()
    expect(screen.getAllByRole('listitem')).toHaveLength(4)
  })
})
