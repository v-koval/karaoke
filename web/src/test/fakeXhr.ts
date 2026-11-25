// FakeXHR records what the code under test sends and lets the test drive
// upload progress and completion deterministically.
type Listener = (ev: ProgressEvent) => void

class FakeUpload {
  listeners: Record<string, Listener[]> = {}
  addEventListener(type: string, fn: Listener) {
    ;(this.listeners[type] ??= []).push(fn)
  }
  emit(type: string, ev: Partial<ProgressEvent>) {
    for (const fn of this.listeners[type] ?? []) fn(ev as ProgressEvent)
  }
}

export class FakeXHR {
  static instances: FakeXHR[] = []
  method = ''
  url = ''
  headers: Record<string, string> = {}
  body: unknown = undefined
  status = 0
  aborted = false
  upload = new FakeUpload()
  listeners: Record<string, Array<() => void>> = {}

  constructor() {
    FakeXHR.instances.push(this)
  }
  open(method: string, url: string) {
    this.method = method
    this.url = url
  }
  setRequestHeader(name: string, value: string) {
    this.headers[name] = value
  }
  addEventListener(type: string, fn: () => void) {
    ;(this.listeners[type] ??= []).push(fn)
  }
  send(body: unknown) {
    this.body = body
  }
  abort() {
    this.aborted = true
    this.fire('abort')
  }
  fire(type: string) {
    for (const fn of this.listeners[type] ?? []) fn()
  }
  progress(loaded: number, total: number) {
    this.upload.emit('progress', { lengthComputable: true, loaded, total })
  }
  respond(status: number) {
    this.status = status
    this.fire('load')
  }
  fail() {
    this.fire('error')
  }

  static reset() {
    FakeXHR.instances = []
  }
  static last(): FakeXHR {
    return FakeXHR.instances[FakeXHR.instances.length - 1]
  }
}
