import { createContext, useCallback, useContext, useSyncExternalStore } from 'react'

// The editor's shared playback position, in song milliseconds. Only the
// preview panel writes it, and only from its single media element's
// currentTime (on animation frames while playing, and on seek/pause/load).
// There is no independent timer: when the media element stops, the clock
// stops. null means nothing is loaded.

export interface MediaClock {
  now(): number | null
  set(ms: number | null): void
  subscribe(listener: () => void): () => void
}

export function createMediaClock(): MediaClock {
  let value: number | null = null
  const listeners = new Set<() => void>()
  return {
    now: () => value,
    set(ms) {
      const next = ms === null || !Number.isFinite(ms) ? null : Math.round(ms)
      if (next === value) return
      value = next
      for (const l of [...listeners]) l()
    },
    subscribe(listener) {
      listeners.add(listener)
      return () => listeners.delete(listener)
    },
  }
}

const IDLE = createMediaClock()

export const MediaClockContext = createContext<MediaClock>(IDLE)

export function useMediaClock(): MediaClock {
  return useContext(MediaClockContext)
}

/**
 * Subscribes to a value derived from the media time; the component re-renders
 * only when the selected value changes (e.g. the active line index).
 */
export function useMediaTime<T>(select: (ms: number | null) => T): T {
  const clock = useMediaClock()
  const snapshot = useCallback(() => select(clock.now()), [clock, select])
  return useSyncExternalStore(clock.subscribe, snapshot, snapshot)
}
