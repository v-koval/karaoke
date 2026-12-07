export class FakeWorker {
  static instances: FakeWorker[] = []

  static reset(): void {
    FakeWorker.instances = []
  }

  readonly messages: unknown[] = []
  readonly url: string
  readonly options?: WorkerOptions
  terminated = false
  onmessage: ((event: { data: unknown }) => void) | null = null
  onerror: ((event: { message: string; preventDefault(): void }) => void) | null = null
  onmessageerror: ((event: { message?: string }) => void) | null = null

  constructor(url: string | URL, options?: WorkerOptions) {
    this.url = String(url)
    this.options = options
    FakeWorker.instances.push(this)
  }

  postMessage(message: unknown): void {
    if (!this.terminated) this.messages.push(message)
  }

  terminate(): void {
    this.terminated = true
  }

  emit(data: unknown): void {
    this.onmessage?.({ data })
  }

  fail(message = 'worker failed'): void {
    this.onerror?.({ message, preventDefault() {} })
  }
}
