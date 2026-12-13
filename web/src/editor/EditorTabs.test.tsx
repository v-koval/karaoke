import { fireEvent, render, screen } from '@testing-library/react'
import { useState } from 'react'
import { describe, expect, it } from 'vitest'
import { EditorTabs } from './EditorTabs'

function Counter() {
  const [n, setN] = useState(0)
  return (
    <button type="button" onClick={() => setN(n + 1)}>
      Счёт {n}
    </button>
  )
}

const tabs = [
  { id: 'design', label: 'Оформление', panel: <p>Панель оформления</p> },
  { id: 'text', label: 'Текст', panel: <Counter /> },
  { id: 'music', label: 'Музыка', panel: <p>Панель музыки</p> },
]

describe('EditorTabs', () => {
  it('selects the first tab and shows only its panel', () => {
    render(<EditorTabs label="Разделы редактора" tabs={tabs} />)
    const list = screen.getByRole('tablist', { name: 'Разделы редактора' })
    const all = screen.getAllByRole('tab')
    expect(all.map((t) => t.textContent)).toEqual(['Оформление', 'Текст', 'Музыка'])
    expect(list).toContainElement(all[0])
    expect(all[0]).toHaveAttribute('aria-selected', 'true')
    expect(all[0]).toHaveAttribute('tabindex', '0')
    expect(all[1]).toHaveAttribute('aria-selected', 'false')
    expect(all[1]).toHaveAttribute('tabindex', '-1')
    const panel = screen.getByRole('tabpanel')
    expect(panel).toHaveTextContent('Панель оформления')
    expect(panel).toHaveAttribute('aria-labelledby', all[0].id)
    expect(all[0]).toHaveAttribute('aria-controls', panel.id)
    expect(screen.queryByText('Панель музыки')).not.toBeVisible()
  })

  it('switches panels on click and keeps hidden panels mounted with their state', () => {
    render(<EditorTabs label="Разделы" tabs={tabs} />)
    fireEvent.click(screen.getByRole('tab', { name: 'Текст' }))
    fireEvent.click(screen.getByRole('button', { name: 'Счёт 0' }))
    expect(screen.getByRole('button', { name: 'Счёт 1' })).toBeVisible()
    fireEvent.click(screen.getByRole('tab', { name: 'Музыка' }))
    expect(screen.getByRole('tabpanel')).toHaveTextContent('Панель музыки')
    expect(screen.getByText('Счёт 1', { selector: 'button' })).not.toBeVisible()
    fireEvent.click(screen.getByRole('tab', { name: 'Текст' }))
    expect(screen.getByRole('button', { name: 'Счёт 1' })).toBeVisible()
  })

  it('moves and activates with arrow keys, wrapping, and Home/End', () => {
    render(<EditorTabs label="Разделы" tabs={tabs} />)
    const [design, text, music] = screen.getAllByRole('tab')
    design.focus()
    fireEvent.keyDown(design, { key: 'ArrowRight' })
    expect(text).toHaveFocus()
    expect(text).toHaveAttribute('aria-selected', 'true')
    fireEvent.keyDown(text, { key: 'ArrowRight' })
    fireEvent.keyDown(music, { key: 'ArrowRight' })
    expect(design).toHaveFocus()
    fireEvent.keyDown(design, { key: 'ArrowLeft' })
    expect(music).toHaveFocus()
    fireEvent.keyDown(music, { key: 'Home' })
    expect(design).toHaveAttribute('aria-selected', 'true')
    fireEvent.keyDown(design, { key: 'End' })
    expect(music).toHaveFocus()
    expect(screen.getByRole('tabpanel')).toHaveTextContent('Панель музыки')
  })

  it('ignores other keys', () => {
    render(<EditorTabs label="Разделы" tabs={tabs} />)
    const [design] = screen.getAllByRole('tab')
    fireEvent.keyDown(design, { key: 'ArrowDown' })
    expect(design).toHaveAttribute('aria-selected', 'true')
  })
})
