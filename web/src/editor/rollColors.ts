import { useLayoutEffect, useState, type RefObject } from 'react'

/** Piano-roll palette; values come from the --roll-* CSS variables of the active theme. */
export interface RollColors {
  white: string
  black: string
  rowLine: string
  octaveLine: string
  beat: string
  bar: string
  note: string
  noteBorder: string
  selected: string
  other: string
  outside: string
  keyWhite: string
  keyBlack: string
  keyLine: string
  keyText: string
  keyActive: string
  rulerBg: string
  rulerText: string
}

const VARS: Record<keyof RollColors, string> = {
  white: '--roll-white',
  black: '--roll-black',
  rowLine: '--roll-row-line',
  octaveLine: '--roll-octave-line',
  beat: '--roll-beat',
  bar: '--roll-bar',
  note: '--roll-note',
  noteBorder: '--roll-note-border',
  selected: '--roll-selected',
  other: '--roll-other',
  outside: '--roll-outside',
  keyWhite: '--roll-key-white',
  keyBlack: '--roll-key-black',
  keyLine: '--roll-key-line',
  keyText: '--roll-key-text',
  keyActive: '--roll-key-active',
  rulerBg: '--roll-ruler-bg',
  rulerText: '--roll-ruler-text',
}

/** Dark palette, used when the stylesheet is not loaded (tests). */
export const FALLBACK_COLORS: RollColors = {
  white: '#1f1d2c',
  black: '#191723',
  rowLine: '#2a2739',
  octaveLine: '#4a4466',
  beat: '#3a3552',
  bar: '#5a5378',
  note: '#f2b84b',
  noteBorder: '#1b1406',
  selected: '#9fc5ff',
  other: '#8b84a8',
  outside: 'rgba(0,0,0,0.45)',
  keyWhite: '#d9d6e6',
  keyBlack: '#2a2739',
  keyLine: '#8b84a8',
  keyText: '#1c1a28',
  keyActive: '#f2b84b',
  rulerBg: '#262338',
  rulerText: '#c9c3e0',
}

export function readRollColors(el: Element): RollColors {
  const style = getComputedStyle(el)
  const out = { ...FALLBACK_COLORS }
  for (const key of Object.keys(VARS) as (keyof RollColors)[]) {
    const v = style.getPropertyValue(VARS[key]).trim()
    if (v) out[key] = v
  }
  return out
}

/** The roll palette for ref's element, re-read when the theme choice or the OS colour scheme changes. */
export function useRollColors(ref: RefObject<Element | null>): RollColors {
  const [colors, setColors] = useState<RollColors>(FALLBACK_COLORS)
  // Layout effect: read the theme palette before the first paint, so a light page never flashes dark.
  useLayoutEffect(() => {
    const refresh = () => {
      if (ref.current) setColors(readRollColors(ref.current))
    }
    refresh()
    const mo = typeof MutationObserver === 'undefined' ? null : new MutationObserver(refresh)
    mo?.observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme'] })
    const mq = typeof window.matchMedia === 'function' ? window.matchMedia('(prefers-color-scheme: light)') : null
    mq?.addEventListener?.('change', refresh)
    return () => {
      mo?.disconnect()
      mq?.removeEventListener?.('change', refresh)
    }
  }, [ref])
  return colors
}
