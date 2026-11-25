import { vi } from 'vitest'

/**
 * jsdom has no 2D canvas. Stubs getContext with a context whose methods are
 * no-ops and whose properties accept writes, so drawing code runs in tests.
 */
export function stubCanvas() {
  const ctx = new Proxy({} as Record<string | symbol, unknown>, {
    get(target, key) {
      if (key in target) return target[key]
      if (key === 'measureText') return () => ({ width: 0 })
      return () => {}
    },
    set(target, key, value) {
      target[key] = value
      return true
    },
  })
  return vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(ctx as unknown as CanvasRenderingContext2D)
}
