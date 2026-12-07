import { sha256 } from 'hash-wasm'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { FakeWorker } from '../test/fakeWorker'
import { solveRegistrationChallengeInWorker } from './registrationPowClient'

vi.mock('hash-wasm', () => ({ sha256: vi.fn() }))

describe('registrationPowClient', () => {
  beforeEach(() => {
    FakeWorker.reset()
    vi.stubGlobal('Worker', FakeWorker)
  })

  it('creates a module worker, resolves the matching result, and terminates', async () => {
    const pending = solveRegistrationChallengeInWorker('00'.repeat(16), 18)
    const worker = FakeWorker.instances[0]
    expect(worker).toBeDefined()
    expect(worker.url).toContain('registrationPow.worker.ts')
    expect(worker.options).toEqual({ type: 'module' })
    expect(worker.messages[0]).toMatchObject({ type: 'solve', challenge: '00'.repeat(16), difficulty: 18 })
    const id = (worker.messages[0] as { id: string }).id

    worker.emit({ type: 'result', id, nonce: '12345' })

    await expect(pending).resolves.toBe('12345')
    expect(worker.terminated).toBe(true)
  })

  it('cancels with AbortError, notifies the worker, and terminates', async () => {
    const pending = solveRegistrationChallengeInWorker('00'.repeat(16), 18)
    const worker = FakeWorker.instances[0]
    const id = (worker.messages[0] as { id: string }).id

    pending.cancel()

    await expect(pending).rejects.toMatchObject({ name: 'AbortError' })
    expect(worker.messages).toContainEqual({ type: 'cancel', id })
    expect(worker.terminated).toBe(true)
  })

  it('ignores stale response IDs without settling or terminating', async () => {
    const pending = solveRegistrationChallengeInWorker('00'.repeat(16), 18)
    const worker = FakeWorker.instances[0]
    const id = (worker.messages[0] as { id: string }).id
    const settled = vi.fn()
    void pending.then(settled)

    worker.emit({ type: 'result', id: 'stale-id', nonce: 'wrong' })
    await Promise.resolve()
    expect(settled).not.toHaveBeenCalled()
    expect(worker.terminated).toBe(false)

    worker.emit({ type: 'result', id, nonce: 'right' })
    await expect(pending).resolves.toBe('right')
  })

  it('rejects worker errors without leaking internals and terminates', async () => {
    const pending = solveRegistrationChallengeInWorker('00'.repeat(16), 18)
    const worker = FakeWorker.instances[0]

    worker.fail('secret WASM failure')

    await expect(pending).rejects.toThrow('Registration proof-of-work failed')
    await expect(pending).rejects.not.toThrow('secret WASM failure')
    expect(worker.terminated).toBe(true)
  })

  it('rejects explicit worker protocol errors and terminates', async () => {
    const pending = solveRegistrationChallengeInWorker('00'.repeat(16), 18)
    const worker = FakeWorker.instances[0]
    const id = (worker.messages[0] as { id: string }).id

    worker.emit({ type: 'error', id, message: 'private detail' })

    await expect(pending).rejects.toThrow('Registration proof-of-work failed')
    expect(worker.terminated).toBe(true)
  })

  it('never falls back to main-thread hashing when Worker is unavailable', async () => {
    vi.stubGlobal('Worker', undefined)

    const pending = solveRegistrationChallengeInWorker('00'.repeat(16), 18)

    await expect(pending).rejects.toMatchObject({ name: 'WorkerUnavailableError' })
    expect(sha256).not.toHaveBeenCalled()
    expect(() => pending.cancel()).not.toThrow()
  })
})
