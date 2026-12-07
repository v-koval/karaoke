import { screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { catalogItem, participantUser, renderWithAuth } from '../test/participantFixtures'
import { CatalogRow } from './CatalogRow'

function renderRow(over = {}, pending = false, onToggleFavorite = vi.fn()) {
  const item = { ...catalogItem('p1', over), package_id: 'secret-package', version: 7, zip: 'secret.zip' }
  renderWithAuth(
    <ul>
      <CatalogRow item={item} favoritePending={pending} onToggleFavorite={onToggleFavorite} />
    </ul>,
    participantUser(),
  )
  return { item, onToggleFavorite }
}

describe('CatalogRow', () => {
  it('renders only safe production metadata and a stable production link', () => {
    renderRow()
    expect(screen.getByRole('link', { name: 'Song One' })).toHaveAttribute('href', '/catalog/p1')
    expect(screen.getByText('Artist')).toBeInTheDocument()
    expect(screen.getByText('Русский')).toBeInTheDocument()
    expect(screen.getByText('Синтез')).toBeInTheDocument()
    expect(screen.getByText('0:05')).toBeInTheDocument()
    expect(screen.queryByText(/secret-package|secret\.zip|Версия|Пакеты|Постановки/)).not.toBeInTheDocument()
  })

  it('exposes favorite state and supports keyboard activation', async () => {
    const { item, onToggleFavorite } = renderRow({ is_favorite: true })
    const button = screen.getByRole('button', { name: 'Избранное: Song One' })
    expect(button).toHaveAttribute('aria-pressed', 'true')
    const user = userEvent.setup()
    button.focus()
    await user.keyboard('{Enter}')
    await user.keyboard(' ')
    expect(onToggleFavorite).toHaveBeenCalledTimes(2)
    expect(onToggleFavorite).toHaveBeenCalledWith(item)
  })

  it('disables only a pending favorite button while preserving its state', () => {
    renderRow({ is_favorite: false }, true)
    expect(screen.getByRole('button', { name: 'Избранное: Song One' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Избранное: Song One' })).toHaveAttribute('aria-pressed', 'false')
  })
})
