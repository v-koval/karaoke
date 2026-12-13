import { useId, useState } from 'react'

export type ThemeMode = 'auto' | 'light' | 'dark'

/** Also read by the inline script in index.html, which applies the choice before first paint. */
export const THEME_STORAGE_KEY = 'karaoke.theme'

const labels: Record<ThemeMode, string> = { auto: 'Авто', light: 'Светлая', dark: 'Тёмная' }

export function readTheme(): ThemeMode {
  try {
    const value = window.localStorage.getItem(THEME_STORAGE_KEY)
    return value === 'light' || value === 'dark' ? value : 'auto'
  } catch {
    return 'auto'
  }
}

export function writeTheme(mode: ThemeMode): void {
  try {
    if (mode === 'auto') window.localStorage.removeItem(THEME_STORAGE_KEY)
    else window.localStorage.setItem(THEME_STORAGE_KEY, mode)
  } catch {
    // The choice still applies to this page when browser storage is unavailable.
  }
}

/** An explicit choice pins data-theme; auto removes it so the CSS follows the OS setting. */
export function applyTheme(mode: ThemeMode): void {
  const root = document.documentElement
  if (mode === 'auto') delete root.dataset.theme
  else root.dataset.theme = mode
}

export function ThemeSwitch() {
  const id = useId()
  const [mode, setMode] = useState<ThemeMode>(readTheme)
  return (
    <span className="theme-switch">
      <label htmlFor={id}>Тема</label>
      <select
        id={id}
        value={mode}
        onChange={(e) => {
          const next = e.target.value as ThemeMode
          setMode(next)
          writeTheme(next)
          applyTheme(next)
        }}
      >
        {(Object.keys(labels) as ThemeMode[]).map((m) => (
          <option key={m} value={m}>
            {labels[m]}
          </option>
        ))}
      </select>
    </span>
  )
}
