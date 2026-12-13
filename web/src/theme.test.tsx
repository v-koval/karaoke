import { fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { applyTheme, readTheme, THEME_STORAGE_KEY, ThemeSwitch, writeTheme } from './theme'

beforeEach(() => {
  window.localStorage.clear()
  delete document.documentElement.dataset.theme
})
afterEach(() => {
  vi.restoreAllMocks()
})

describe('theme preference', () => {
  it('defaults to auto', () => {
    expect(readTheme()).toBe('auto')
  })

  it.each(['', 'LIGHT', 'blue', 'null'])('treats unknown value %j as auto', (value) => {
    window.localStorage.setItem(THEME_STORAGE_KEY, value)
    expect(readTheme()).toBe('auto')
  })

  it('round-trips light and dark', () => {
    writeTheme('light')
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBe('light')
    expect(readTheme()).toBe('light')
    writeTheme('dark')
    expect(readTheme()).toBe('dark')
  })

  it('stores auto by forgetting the choice', () => {
    writeTheme('light')
    writeTheme('auto')
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBeNull()
  })

  it('survives unavailable storage', () => {
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('blocked')
    })
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('blocked')
    })
    expect(readTheme()).toBe('auto')
    expect(() => writeTheme('light')).not.toThrow()
  })

  it('sets data-theme for an explicit choice and removes it for auto', () => {
    applyTheme('light')
    expect(document.documentElement.dataset.theme).toBe('light')
    applyTheme('dark')
    expect(document.documentElement.dataset.theme).toBe('dark')
    applyTheme('auto')
    expect(document.documentElement.dataset.theme).toBeUndefined()
  })
})

describe('ThemeSwitch', () => {
  it('shows the stored choice and applies and stores a new one', () => {
    window.localStorage.setItem(THEME_STORAGE_KEY, 'dark')
    render(<ThemeSwitch />)
    const select = screen.getByLabelText('Тема') as HTMLSelectElement
    expect(select.value).toBe('dark')
    expect([...select.options].map((o) => o.text)).toEqual(['Авто', 'Светлая', 'Тёмная'])
    fireEvent.change(select, { target: { value: 'light' } })
    expect(document.documentElement.dataset.theme).toBe('light')
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBe('light')
    fireEvent.change(select, { target: { value: 'auto' } })
    expect(document.documentElement.dataset.theme).toBeUndefined()
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBeNull()
  })

  it('gives each switch on a page its own label target', () => {
    render(
      <>
        <ThemeSwitch />
        <ThemeSwitch />
      </>,
    )
    expect(screen.getAllByLabelText('Тема')).toHaveLength(2)
  })
})
