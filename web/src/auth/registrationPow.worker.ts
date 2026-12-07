/// <reference lib="webworker" />

import { solveRegistrationChallenge } from './registrationPow'

type SolveRequest = { type: 'solve'; id: string; challenge: string; difficulty: number }
type CancelRequest = { type: 'cancel'; id: string }
type WorkerRequest = SolveRequest | CancelRequest
type WorkerResponse =
  | { type: 'result'; id: string; nonce: string }
  | { type: 'error'; id: string; message: string }

const workerScope = self as unknown as {
  postMessage(message: WorkerResponse): void
  addEventListener(type: 'message', listener: (event: MessageEvent<WorkerRequest>) => void): void
}

let currentRequest: string | null = null

workerScope.addEventListener('message', (event) => {
  const request = event.data
  if (!request || typeof request !== 'object') return
  if (request.type === 'cancel') {
    if (request.id === currentRequest) currentRequest = null
    return
  }
  if (request.type !== 'solve' || typeof request.id !== 'string') return

  const { id, challenge, difficulty } = request
  currentRequest = id
  void solveRegistrationChallenge(challenge, difficulty, () => currentRequest !== id)
    .then((nonce) => {
      if (currentRequest !== id) return
      currentRequest = null
      workerScope.postMessage({ type: 'result', id, nonce })
    })
    .catch(() => {
      if (currentRequest !== id) return
      currentRequest = null
      workerScope.postMessage({ type: 'error', id, message: 'Registration proof-of-work failed' })
    })
})
