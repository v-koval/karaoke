export type CancellablePromise<T> = Promise<T> & { cancel(): void }

export class WorkerUnavailableError extends Error {
  constructor() {
    super('Web Worker is unavailable')
    this.name = 'WorkerUnavailableError'
  }
}

type WorkerResponse =
  | { type: 'result'; id: string; nonce: string }
  | { type: 'error'; id: string; message?: string }

let nextRequestId = 0

function failure(): Error {
  return new Error('Registration proof-of-work failed')
}

/** Runs registration PoW only in a dedicated worker; there is no CPU fallback. */
export function solveRegistrationChallengeInWorker(challenge: string, difficulty: number): CancellablePromise<string> {
  let worker: Worker | null = null
  let settled = false
  let rejectPromise: (reason: Error | DOMException) => void = () => undefined
  const id = `registration-pow-${++nextRequestId}`

  const promise = new Promise<string>((resolve, reject) => {
    rejectPromise = reject
    if (typeof Worker === 'undefined') {
      settled = true
      reject(new WorkerUnavailableError())
      return
    }
    try {
      worker = new Worker(new URL('./registrationPow.worker.ts', import.meta.url), { type: 'module' })
    } catch {
      settled = true
      reject(new WorkerUnavailableError())
      return
    }

    const finish = (callback: () => void) => {
      if (settled) return
      settled = true
      worker?.terminate()
      callback()
    }

    worker.onmessage = (event: MessageEvent<WorkerResponse>) => {
      const data = event.data
      if (!data || data.id !== id) return
      if (data.type === 'result' && typeof data.nonce === 'string') {
        finish(() => resolve(data.nonce))
      } else if (data.type === 'error') {
        finish(() => reject(failure()))
      }
    }
    worker.onerror = (event) => {
      event.preventDefault()
      finish(() => reject(failure()))
    }
    worker.onmessageerror = () => finish(() => reject(failure()))
    worker.postMessage({ type: 'solve', id, challenge, difficulty })
  }) as CancellablePromise<string>

  promise.cancel = () => {
    if (settled) return
    settled = true
    try {
      worker?.postMessage({ type: 'cancel', id })
    } finally {
      worker?.terminate()
    }
    rejectPromise(new DOMException('Registration proof-of-work was cancelled', 'AbortError'))
  }
  return promise
}
