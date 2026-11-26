// Russian UI labels shared by production pages.

export const LANGUAGE_LABELS: Record<string, string> = { ru: 'Русский', en: 'Английский' }

const STATUS_LABELS: Record<string, string> = {
  uploaded: 'Ожидает исходник',
  needs_editing: 'Требуется редактирование',
  published: 'Опубликовано',
  failed: 'Ошибка обработки',
  cancelled: 'Отменено',
  processing: 'Обработка',
  rendering: 'Рендеринг',
}

export function statusLabel(status: string, progress?: number): string {
  const label = STATUS_LABELS[status] ?? status
  if ((status === 'processing' || status === 'rendering') && progress !== undefined) return `${label} ${progress}%`
  return label
}

export const STAGE_LABELS: Record<string, string> = {
  ingest: 'проверка исходника',
  separate: 'разделение на дорожки',
  transcribe_lyrics: 'распознавание текста',
  transcribe_score: 'распознавание нот',
  render_preview: 'предпрослушивание',
  render_package: 'рендеринг пакета',
}

export function formatDateTime(iso: string): string {
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) ? iso : d.toLocaleString('ru-RU')
}

/** Formats a duration between two server timestamps as m:ss or h:mm:ss. */
export function formatElapsed(fromIso: string, toIso: string): string | null {
  const ms = Date.parse(toIso) - Date.parse(fromIso)
  if (!Number.isFinite(ms) || ms < 0) return null
  const total = Math.floor(ms / 1000)
  const h = Math.floor(total / 3600)
  const m = Math.floor((total % 3600) / 60)
  const s = String(total % 60).padStart(2, '0')
  return h > 0 ? `${h}:${String(m).padStart(2, '0')}:${s}` : `${m}:${s}`
}

export const JOB_STATUS_LABELS: Record<string, string> = {
  queued: 'В очереди',
  leased: 'Выполняется',
  succeeded: 'Готово',
  failed: 'Ошибка',
  cancelled: 'Отменено',
}
