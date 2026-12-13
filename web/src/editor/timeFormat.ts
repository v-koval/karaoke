/** Milliseconds as m:ss.mmm (minutes are not wrapped into hours). */
export function formatTime(ms: number): string {
  const total = Math.max(0, Math.round(ms))
  const m = Math.floor(total / 60000)
  const s = Math.floor((total % 60000) / 1000)
  const frac = total % 1000
  return `${m}:${String(s).padStart(2, '0')}.${String(frac).padStart(3, '0')}`
}

const CLOCK = /^(\d+):([0-5]\d)(?:[.,](\d{1,3}))?$/

/** Parses m:ss[.mmm] (comma allowed) or plain integer milliseconds; null when malformed. */
export function parseTime(raw: string): number | null {
  const text = raw.trim()
  if (/^\d+$/.test(text)) return Number(text)
  const m = CLOCK.exec(text)
  if (!m) return null
  const frac = m[3] ? Number(m[3].padEnd(3, '0')) : 0
  return Number(m[1]) * 60000 + Number(m[2]) * 1000 + frac
}
