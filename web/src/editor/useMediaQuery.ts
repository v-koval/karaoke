import { useEffect, useState } from 'react'

/** Tracks a CSS media query; without matchMedia (tests, old engines) it reports `fallback`. */
export function useMediaQuery(query: string, fallback = true): boolean {
  const read = () => (typeof window.matchMedia === 'function' ? window.matchMedia(query).matches : fallback)
  const [matches, setMatches] = useState(read)
  useEffect(() => {
    if (typeof window.matchMedia !== 'function') return
    const mql = window.matchMedia(query)
    const onChange = () => setMatches(mql.matches)
    onChange()
    mql.addEventListener('change', onChange)
    return () => mql.removeEventListener('change', onChange)
  }, [query])
  return matches
}
