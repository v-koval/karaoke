import { useEffect, useId, useRef, useState } from 'react'
import { ApiError, isAbort } from '../api/client'
import { getPipelineOptions, reprocessProduction, type PipelineOptions } from '../api/pipeline'

const TRANSCRIBER_LABELS: Record<string, string> = {
  basic_pitch: 'Basic Pitch (как раньше)',
  mr_mt3: 'MR-MT3',
  stem_ensemble: 'По инструментам (новый)',
}

function errorText(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.code === 'job_active') return 'Уже идёт обработка — дождитесь её окончания'
    if (err.code === 'no_source') return 'У постановки нет исходника'
    if (err.code === 'invalid_combination') return 'Для распознавания по инструментам нужно разделение htdemucs_6s'
    if (err.code === 'invalid_model') return 'Эта модель недоступна на сервере'
  }
  return 'Не удалось запустить повторную обработку'
}

/** Manual full reprocess from the source with chosen models (editors and admins). */
export function ReprocessPanel({ productionId, onStarted, published = false, active = false }: { productionId: string; onStarted(): void; published?: boolean; active?: boolean }) {
  const ids = useId()
  const bodyId = `${ids}-body`
  const [open, setOpen] = useState(false)
  const [options, setOptions] = useState<PipelineOptions | null>(null)
  const [whisper, setWhisper] = useState('')
  const [demucs, setDemucs] = useState('')
  const [score, setScore] = useState('')
  const [keep, setKeep] = useState(true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [message, setMessage] = useState('')
  const alive = useRef(true)

  useEffect(() => {
    alive.current = true
    return () => {
      alive.current = false
    }
  }, [])

  useEffect(() => {
    if (!open || options) return
    const ctrl = new AbortController()
    getPipelineOptions(ctrl.signal).then(
      (o) => {
        setOptions(o)
        setWhisper(o.whisper_model.default)
        const sixStems = o.score_transcriber.default === 'stem_ensemble' && o.demucs_model.allowed.includes('htdemucs_6s')
        setDemucs(sixStems ? 'htdemucs_6s' : o.demucs_model.default)
        setScore(o.score_transcriber.default)
      },
      (err) => {
        if (!isAbort(err)) setError('Не удалось загрузить список моделей')
      },
    )
    return () => ctrl.abort()
  }, [open, options])

  const toggle = () => {
    setError('')
    setOpen(!open)
  }

  const chooseScore = (value: string) => {
    setScore(value)
    if (value === 'stem_ensemble' && options?.demucs_model.allowed.includes('htdemucs_6s')) setDemucs('htdemucs_6s')
  }

  const start = async () => {
    setBusy(true)
    setError('')
    setMessage('')
    try {
      await reprocessProduction(productionId, { whisper_model: whisper, demucs_model: demucs, score_transcriber: score, keep_lyrics: keep })
      if (!alive.current) return
      setMessage('Повторная обработка запущена. Результат станет новой ревизией.')
      onStarted()
    } catch (err) {
      if (alive.current) setError(errorText(err))
    } finally {
      if (alive.current) setBusy(false)
    }
  }

  return (
    <section className="card reprocess-panel">
      <button type="button" aria-expanded={open} disabled={active} aria-controls={open && options ? bodyId : undefined} onClick={toggle}>
        Повторная обработка
      </button>
      {open && !options && !error && <p className="muted">Загрузка…</p>}
      {open && options && (
        <div id={bodyId} className="reprocess-body">
          <p className="hint">
            Песня будет заново разделена, распознаны текст и ноты. Старые ревизии сохранятся. Если модели те же, что в прошлый раз, новая ревизия не
            появится.{published ? ' Опубликованная версия останется доступной.' : ''}
          </p>
          <label htmlFor={`${ids}-demucs`}>Разделение (Demucs)</label>
          <select id={`${ids}-demucs`} value={demucs} onChange={(e) => setDemucs(e.target.value)}>
            {options.demucs_model.allowed.map((m) => <option key={m} value={m}>{m}</option>)}
          </select>
          <label htmlFor={`${ids}-score`}>Распознавание нот</label>
          <select id={`${ids}-score`} value={score} onChange={(e) => chooseScore(e.target.value)}>
            {options.score_transcriber.allowed.map((m) => <option key={m} value={m}>{TRANSCRIBER_LABELS[m] ?? m}</option>)}
          </select>
          <label htmlFor={`${ids}-whisper`}>Распознавание текста (Whisper)</label>
          <select id={`${ids}-whisper`} value={whisper} onChange={(e) => setWhisper(e.target.value)}>
            {options.whisper_model.allowed.map((m) => <option key={m} value={m}>{m}</option>)}
          </select>
          <label>
            <input type="checkbox" checked={keep} onChange={(e) => setKeep(e.target.checked)} /> Сохранить текущий текст
          </label>
          {keep && <p className="hint">Распознанный текст будет доступен в панели «Эталонный текст».</p>}
          {active && <p className="hint">Идёт обработка — повторный запуск станет доступен после её окончания.</p>}
          <div className="actions">
            <button type="button" className="primary" onClick={() => void start()} disabled={busy || active}>Запустить</button>
          </div>
        </div>
      )}
      {error && <p className="field-error" role="alert">{error}</p>}
      <p role="status" aria-live="polite">{message}</p>
    </section>
  )
}
