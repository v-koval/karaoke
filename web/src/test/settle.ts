import { act } from '@testing-library/react'
import { vi } from 'vitest'

// Node's setImmediate is not faked by vi.useFakeTimers({ toFake: ['setTimeout', ...] })
// and lets real I/O callbacks (fetch Response bodies) run. Typed locally:
// the web tsconfig does not include Node types.
const setImmediate = (globalThis as unknown as { setImmediate(cb: () => void): void }).setImmediate

/**
 * Advances faked setTimeout by `ms`, then drains promises, macrotasks and
 * React updates a few times so chained fetch/state work completes.
 */
export async function settle(ms = 0) {
  for (let i = 0; i < 5; i++) {
    await act(async () => {
      await vi.advanceTimersByTimeAsync(i === 0 ? ms : 0)
      await new Promise<void>((r) => setImmediate(r))
    })
  }
}
