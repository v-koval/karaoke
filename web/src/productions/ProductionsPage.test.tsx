import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it } from 'vitest'
import { stubFetch } from '../test/fetchRoutes'
import { ProductionsPage } from './ProductionsPage'

function renderPage() {
  return render(
    <MemoryRouter>
      <ProductionsPage />
    </MemoryRouter>,
  )
}

describe('ProductionsPage', () => {
  it('lists productions with metadata, status and link', async () => {
    stubFetch({ 'GET /v1/productions': { status: 200, body: { items: [{
      id: 'p1', title: 'Калинка', artist: 'Народная', language: 'ru', status: 'needs_editing', created_by: 'u1',
      source_id: 's1', created_at: '2026-11-25T10:00:00Z', updated_at: '2026-11-25T11:30:00Z',
    }] } } })
    renderPage()
    const link = await screen.findByRole('link', { name: 'Калинка' })
    expect(link).toHaveAttribute('href', '/productions/p1')
    expect(screen.getByText('Народная')).toBeInTheDocument()
    expect(screen.getByText('Русский')).toBeInTheDocument()
    expect(screen.getByText('Требуется редактирование')).toBeInTheDocument()
    expect(screen.getByText(new Date('2026-11-25T11:30:00Z').toLocaleString('ru-RU'))).toBeInTheDocument()
  })

  it('marks a production taken out of the catalog', async () => {
    stubFetch({ 'GET /v1/productions': { status: 200, body: { items: [{
      id: 'p1', title: 'Калинка', artist: 'Народная', language: 'ru', status: 'published', created_by: 'u1',
      source_id: 's1', created_at: '2026-11-25T10:00:00Z', updated_at: '2026-11-25T11:30:00Z',
      has_packages: true, unpublished_at: '2026-12-17T09:30:00Z',
    }] } } })
    renderPage()
    expect(await screen.findByText('Снята с публикации')).toBeInTheDocument()
    expect(screen.queryByText('Опубликовано')).toBeNull()
  })

  it('shows the empty state', async () => {
    stubFetch({ 'GET /v1/productions': { status: 200, body: { items: [] } } })
    renderPage()
    expect(await screen.findByText('Постановок пока нет.')).toBeInTheDocument()
    expect(screen.getAllByRole('link', { name: 'Загрузить исходник' })[0]).toHaveAttribute('href', '/productions/new')
  })

  it('shows a load error', async () => {
    stubFetch({ 'GET /v1/productions': { status: 500, body: { code: 'internal_error', message: 'db down' } } })
    renderPage()
    expect(await screen.findByRole('alert')).toHaveTextContent('Не удалось загрузить список постановок.')
  })
})
