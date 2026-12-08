import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { catalogItem, participantUser, renderWithAuth } from '../test/participantFixtures'
import { LibrarySections } from './LibrarySections'

const defaults = {
  favorites: [] as ReturnType<typeof catalogItem>[],
  history: [] as (ReturnType<typeof catalogItem> & { last_opened_at: string })[],
  favoritesLoading: false,
  historyLoading: false,
  favoritesError: false,
  historyError: false,
  favoritesNextCursor: null as string | null,
  historyNextCursor: null as string | null,
  favoritesAppendPending: false,
  historyAppendPending: false,
  favoritesAppendError: false,
  historyAppendError: false,
  historyActionError: null as 'delete' | 'clear' | null,
  pendingFavorites: new Set<string>(),
  onToggleFavorite: vi.fn(),
  onDeleteHistory: vi.fn(),
  onClearHistory: vi.fn(),
  onLoadMoreFavorites: vi.fn(),
  onLoadMoreHistory: vi.fn(),
}

function renderSections(over: Partial<typeof defaults> = {}) {
  const props = {
    ...defaults,
    onToggleFavorite: vi.fn(),
    onDeleteHistory: vi.fn(),
    onClearHistory: vi.fn(),
    onLoadMoreFavorites: vi.fn(),
    onLoadMoreHistory: vi.fn(),
    ...over,
  }
  renderWithAuth(<LibrarySections {...props} />, participantUser())
  return props
}

beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
  vi.spyOn(Storage.prototype, 'setItem')
})

afterEach(() => {
  expect(Storage.prototype.setItem).not.toHaveBeenCalled()
  expect(localStorage.length).toBe(0)
  expect(sessionStorage.length).toBe(0)
  vi.restoreAllMocks()
})

describe('LibrarySections', () => {
  it('places recent history before favorites and shows concise independent empty hints', () => {
    renderSections()
    const recent = screen.getByRole('region', { name: 'Недавние' })
    const favorites = screen.getByRole('region', { name: 'Избранное' })
    expect(recent.compareDocumentPosition(favorites) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(within(recent).getByText('История открытий пока пуста.')).toBeInTheDocument()
    expect(within(favorites).getByText('Добавьте песни в избранное.')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('keeps loading and error states independent', () => {
    renderSections({
      favorites: [catalogItem('p1', { is_favorite: true })],
      favoritesError: true,
      historyLoading: true,
    })
    expect(screen.getByText('Не удалось загрузить избранное.')).toBeInTheDocument()
    expect(screen.getByText('Загрузка истории…')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Song One' })).toBeInTheDocument()
  })

  it('requires confirmation for one history deletion and never calls favorite deletion', async () => {
    const props = renderSections({
      history: [{ ...catalogItem('p1'), last_opened_at: '2026-12-03T10:05:00Z' }],
    })
    const user = userEvent.setup()
    await user.click(screen.getByRole('button', { name: 'Удалить из истории: Song One' }))
    expect(props.onDeleteHistory).not.toHaveBeenCalled()
    expect(props.onToggleFavorite).not.toHaveBeenCalled()
    await user.click(screen.getByRole('button', { name: 'Подтвердить удаление' }))
    expect(props.onDeleteHistory).toHaveBeenCalledWith('p1')
    expect(props.onDeleteHistory).toHaveBeenCalledTimes(1)
    expect(props.onToggleFavorite).not.toHaveBeenCalled()
  })

  it('requires confirmation for clear-all and does not remove favorites', async () => {
    const props = renderSections({
      favorites: [catalogItem('p1', { is_favorite: true })],
      history: [{ ...catalogItem('p1'), last_opened_at: '2026-12-03T10:05:00Z' }],
    })
    const user = userEvent.setup()
    await user.click(screen.getByRole('button', { name: 'Очистить историю' }))
    expect(props.onClearHistory).not.toHaveBeenCalled()
    await user.click(screen.getByRole('button', { name: 'Подтвердить очистку' }))
    expect(props.onClearHistory).toHaveBeenCalledTimes(1)
    expect(props.onToggleFavorite).not.toHaveBeenCalled()
    expect(within(screen.getByRole('region', { name: 'Избранное' })).getByRole('link', { name: 'Song One' })).toBeInTheDocument()
  })

  it('moves focus into single-delete confirmation and restores it on Escape, cancel and confirm', async () => {
    const props = renderSections({
      history: [{ ...catalogItem('p1'), last_opened_at: '2026-12-03T10:05:00Z' }],
    })
    const user = userEvent.setup()
    const trigger = screen.getByRole('button', { name: 'Удалить из истории: Song One' })
    trigger.focus()
    await user.keyboard('{Enter}')
    expect(screen.getByRole('group', { name: 'Удалить «Song One» из истории?' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Подтвердить удаление' })).toHaveFocus()
    await user.keyboard('{Escape}')
    expect(trigger).toHaveFocus()
    expect(props.onDeleteHistory).not.toHaveBeenCalled()

    await user.keyboard('{Enter}')
    await user.tab()
    expect(screen.getByRole('button', { name: 'Отмена' })).toHaveFocus()
    await user.keyboard('{Enter}')
    expect(trigger).toHaveFocus()
    await user.keyboard('{Enter}')
    await user.keyboard('{Enter}')
    expect(props.onDeleteHistory).toHaveBeenCalledWith('p1')
    expect(trigger).toHaveFocus()
  })

  it('names clear-all confirmation and restores focus to its trigger', async () => {
    const props = renderSections({
      history: [{ ...catalogItem('p1'), last_opened_at: '2026-12-03T10:05:00Z' }],
    })
    const user = userEvent.setup()
    const trigger = screen.getByRole('button', { name: 'Очистить историю' })
    trigger.focus()
    await user.keyboard('{Enter}')
    expect(screen.getByRole('group', { name: 'Очистить всю историю открытий?' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Подтвердить очистку' })).toHaveFocus()
    await user.keyboard('{Enter}')
    expect(props.onClearHistory).toHaveBeenCalledTimes(1)
    expect(trigger).toHaveFocus()
  })

  it('hides load-more while a section snapshot is loading', () => {
    renderSections({
      favorites: [catalogItem('p1', { is_favorite: true })],
      history: [{ ...catalogItem('p2'), last_opened_at: '2026-12-03T10:05:00Z' }],
      favoritesNextCursor: 'fav-1',
      historyNextCursor: 'hist-1',
      favoritesLoading: true,
      historyLoading: true,
    })
    expect(screen.queryByRole('button', { name: 'Показать ещё избранное' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Показать ещё историю' })).not.toBeInTheDocument()
  })

  it('renders the distinct clear-history action failure', () => {
    renderSections({ historyActionError: 'clear' })
    expect(screen.getByText('Не удалось очистить историю. Повторите попытку.')).toBeInTheDocument()
    expect(screen.queryByText('Не удалось загрузить историю.')).not.toBeInTheDocument()
  })

  it('exposes the mobile wrapping confirmation hook for long unbroken titles', async () => {
    const longTitle = 'Unbroken'.repeat(30)
    renderSections({
      history: [{ ...catalogItem('p1', { title: longTitle }), last_opened_at: '2026-12-03T10:05:00Z' }],
    })
    const user = userEvent.setup()
    await user.click(screen.getByRole('button', { name: `Удалить из истории: ${longTitle}` }))
    expect(screen.getByRole('group', { name: `Удалить «${longTitle}» из истории?` })).toHaveClass('catalog-confirm')
  })

  it('does not render signed URLs, package fields or library data in browser storage', () => {
    const unsafeHistory = {
      ...catalogItem('p1'),
      last_opened_at: '2026-12-03T10:05:00Z',
      package_id: 'private-package',
      video: 'https://storage.example/private?signature=secret',
      position_ms: 2000,
    }
    renderSections({ history: [unsafeHistory] })
    expect(screen.queryByText(/private-package|signature=secret|2000/)).not.toBeInTheDocument()
  })
})
