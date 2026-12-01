import { useCallback, useEffect, useId, useMemo, useRef, useState } from 'react'
import { ApiError, isAbort } from '../api/client'
import { isActiveJob, listJobs } from '../api/jobs'
import { getPreviewUrl, listSoundFonts, MAX_PREVIEW_MS, requestPreview, type PreviewRequest, type SoundFont } from '../api/previews'
import { getSourceUrl } from '../api/productions'
import {
  accompanimentLabels,
  readAccompanimentPreference,
  writeAccompanimentPreference,
  type AccompanimentMode,
} from '../accompaniment'
import { useOptionalAuth } from '../auth/AuthProvider'
import { useMediaClock, useMediaTime, type MediaClock } from './mediaClock'

export interface PreviewPanelProps {
  productionId: string
  /** The saved revision to render, or a getter for the latest one (read after saving). */
  revisionId: string | null | (() => string | null)
  durationMs: number
  /** Shared playback clock; defaults to the editor's MediaClockContext. */
  clock?: MediaClock
  /** Unsaved edits are saved before a preview is requested. */
  dirty: boolean
  saveNow(): Promise<void>
  pollMs?: number
}

export interface Range {
  start: number
  end: number
}

type Mode = AccompanimentMode | 'original'
type Phase = 'idle' | 'saving' | 'requesting' | 'rendering' | 'loading-url' | 'ready' | 'failed' | 'cancelled'
type RenderedPreview = { jobId: string; mode: AccompanimentMode; range: Range; url: string }

/** What the media element currently holds and how its time maps to song time. */
interface Loaded {
  mode: Mode
  range: Range
}

export const POLL_MS = 1000

const seconds = (ms: number) => String(Number((ms / 1000).toFixed(3)))

/** Validates a range typed in seconds; returns it in integer ms or a Russian message. */
export function parseRange(startText: string, endText: string, durationMs: number): Range | string {
  const s = Number(startText.replace(',', '.'))
  const e = Number(endText.replace(',', '.'))
  if (startText.trim() === '' || endText.trim() === '' || !Number.isFinite(s) || !Number.isFinite(e)) return 'Введите время в секундах'
  const start = Math.round(s * 1000)
  const end = Math.round(e * 1000)
  if (start < 0) return 'Начало не может быть меньше 0'
  if (end <= start) return 'Конец должен быть позже начала'
  if (end > durationMs) return `Конец не может быть позже конца песни (${seconds(durationMs)} с)`
  if (end - start > MAX_PREVIEW_MS) return 'Фрагмент не может быть длиннее 30 с'
  return { start, end }
}

function requestMessage(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.status === 0) return 'Нет связи с сервером — попробуйте ещё раз'
    if (err.status === 401) return 'Сессия истекла — войдите снова'
    return err.message
  }
  return 'Не удалось запросить рендер'
}

/**
 * Server-rendered preview of a range (at most 30 s) and synchronized
 * listening. One <audio> element plays either a rendered accompaniment
 * (currentTime 0 = range start) or the authorized original-with-vocals source
 * (currentTime = range start + relative position). Switching keeps the
 * relative position and play state. The shared media clock is written only
 * from that element's currentTime: on animation frames while playing and on
 * seek/pause/load — there is no independent timer.
 */
export function PreviewPanel({ productionId, revisionId, durationMs, clock: clockProp, dirty, saveNow, pollMs = POLL_MS }: PreviewPanelProps) {
  const contextClock = useMediaClock()
  const clock = clockProp ?? contextClock
  const auth = useOptionalAuth()
  const expireRef = useRef(auth?.expire)
  expireRef.current = auth?.expire
  const ids = useId()

  const [soundFonts, setSoundFonts] = useState<SoundFont[] | null>(null)
  const [sfError, setSfError] = useState(false)
  const [soundFontId, setSoundFontId] = useState('')
  const [startText, setStartText] = useState('0')
  const [endText, setEndText] = useState(() => seconds(Math.min(MAX_PREVIEW_MS, durationMs)))
  const [phase, setPhase] = useState<Phase>('idle')
  const [progress, setProgress] = useState(0)
  const [offline, setOffline] = useState(false)
  const [alert, setAlert] = useState<string | null>(null)
  const [rendered, setRendered] = useState<RenderedPreview | null>(null)
  const [accompaniment, setAccompaniment] = useState<AccompanimentMode>(() => readAccompanimentPreference())
  const [mode, setMode] = useState<Mode>(accompaniment)
  const [mediaError, setMediaError] = useState(false)
  const [, setLoadedVersion] = useState(0)

  const parsed = useMemo(() => parseRange(startText, endText, durationMs), [startText, endText, durationMs])
  const formRange = typeof parsed === 'string' ? null : parsed

  const audioRef = useRef<HTMLAudioElement>(null)
  const loadedRef = useRef<Loaded | null>(null)
  const pendingRef = useRef<{ rel: number; play: boolean } | null>(null)
  const errorRelRef = useRef(0)
  const rafRef = useRef<number | null>(null)
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const ctrlRef = useRef<AbortController | null>(null)
  const sourceUrlRef = useRef<string | null>(null)
  const disposed = useRef(false)
  // Every source change (switch, URL refresh, finished render) is a new
  // generation; a slower request of an older one is aborted and ignored, so it
  // can neither replace the newer source nor report its errors or a 401.
  const switchGenRef = useRef(0)
  const switchCtrlRef = useRef<AbortController | null>(null)
  const beginSwitch = () => {
    switchCtrlRef.current?.abort()
    const ctrl = new AbortController()
    switchCtrlRef.current = ctrl
    switchGenRef.current += 1
    return { gen: switchGenRef.current, signal: ctrl.signal }
  }
  const isCurrent = (gen: number) => !disposed.current && gen === switchGenRef.current
  const revisionRef = useRef(revisionId)
  revisionRef.current = revisionId

  // ---- time mapping (the media element is the only timing source) ----

  const relOf = useCallback((el: HTMLMediaElement, loaded: Loaded) =>
    loaded.mode === 'original' ? el.currentTime - loaded.range.start / 1000 : el.currentTime, [])

  const publish = useCallback(() => {
    const el = audioRef.current
    const loaded = loadedRef.current
    if (!el || !loaded) return
    clock.set(loaded.mode === 'original' ? el.currentTime * 1000 : loaded.range.start + el.currentTime * 1000)
  }, [clock])

  const seekRel = useCallback((relSec: number) => {
    const el = audioRef.current
    const loaded = loadedRef.current
    if (!el || !loaded) return
    const len = (loaded.range.end - loaded.range.start) / 1000
    const rel = Math.min(len, Math.max(0, relSec))
    el.currentTime = loaded.mode === 'original' ? loaded.range.start / 1000 + rel : rel
    publish()
  }, [publish])

  /** Loads url into the single media element, to resume at relSec. */
  const load = useCallback((next: Loaded, url: string, relSec: number, play: boolean) => {
    const el = audioRef.current
    if (!el) return
    if (!el.paused) el.pause()
    loadedRef.current = next
    pendingRef.current = { rel: relSec, play }
    setMediaError(false)
    el.src = url
    setMode(next.mode)
    setLoadedVersion((v) => v + 1)
  }, [])

  // Media element events.
  useEffect(() => {
    const el = audioRef.current
    if (!el) return
    const tick = () => {
      rafRef.current = null
      const loaded = loadedRef.current
      if (!loaded || el.paused) return
      const lengthMs = loaded.range.end - loaded.range.start
      if (relOf(el, loaded) * 1000 >= lengthMs) {
        el.currentTime = loaded.mode === 'original' ? loaded.range.end / 1000 : lengthMs / 1000
        el.pause()
        publish()
        return
      }
      publish()
      rafRef.current = requestAnimationFrame(tick)
    }
    const stopLoop = () => {
      if (rafRef.current !== null) cancelAnimationFrame(rafRef.current)
      rafRef.current = null
    }
    const onPlay = () => {
      if (rafRef.current === null) rafRef.current = requestAnimationFrame(tick)
    }
    const onPause = () => {
      stopLoop()
      publish()
    }
    const onLoaded = () => {
      const p = pendingRef.current
      pendingRef.current = null
      seekRel(p?.rel ?? 0)
      if (p?.play) void el.play()?.catch(() => {})
    }
    const onError = () => {
      const loaded = loadedRef.current
      if (!loaded || !el.getAttribute('src')) return
      errorRelRef.current = Math.max(0, relOf(el, loaded))
      stopLoop()
      setMediaError(true)
    }
    const onQuietTime = () => {
      if (el.paused) publish()
    }
    el.addEventListener('play', onPlay)
    el.addEventListener('pause', onPause)
    el.addEventListener('ended', onPause)
    el.addEventListener('loadedmetadata', onLoaded)
    el.addEventListener('error', onError)
    el.addEventListener('seeked', onQuietTime)
    el.addEventListener('timeupdate', onQuietTime)
    return () => {
      stopLoop()
      el.removeEventListener('play', onPlay)
      el.removeEventListener('pause', onPause)
      el.removeEventListener('ended', onPause)
      el.removeEventListener('loadedmetadata', onLoaded)
      el.removeEventListener('error', onError)
      el.removeEventListener('seeked', onQuietTime)
      el.removeEventListener('timeupdate', onQuietTime)
    }
  }, [publish, seekRel, relOf])

  // Never play in a background tab.
  useEffect(() => {
    const onVisibility = () => {
      const el = audioRef.current
      if (document.hidden && el && !el.paused) el.pause()
    }
    document.addEventListener('visibilitychange', onVisibility)
    return () => document.removeEventListener('visibilitychange', onVisibility)
  }, [])

  // SoundFonts; and cleanup of polling, requests, playback and the clock.
  useEffect(() => {
    disposed.current = false
    const ctrl = new AbortController()
    listSoundFonts(ctrl.signal).then(
      (items) => setSoundFonts(items),
      (err) => {
        if (!isAbort(err)) setSfError(true)
      },
    )
    const audio = audioRef.current
    return () => {
      disposed.current = true
      ctrl.abort()
      ctrlRef.current?.abort()
      switchCtrlRef.current?.abort()
      if (timerRef.current !== null) clearTimeout(timerRef.current)
      timerRef.current = null
      if (audio && !audio.paused) audio.pause()
      clock.set(null)
    }
  }, [clock])

  // Before any render, the original follows the range typed in the form.
  useEffect(() => {
    const loaded = loadedRef.current
    if (!formRange || rendered || !loaded || loaded.mode !== 'original') return
    if (loaded.range.start === formRange.start && loaded.range.end === formRange.end) return
    loadedRef.current = { mode: 'original', range: formRange }
    seekRel(0)
  }, [formRange, rendered, seekRel])

  const expireIf401 = (err: unknown) => {
    if (err instanceof ApiError && err.status === 401) expireRef.current?.()
  }

  // ---- render request and polling ----

  const fetchPreviewUrl = useCallback(async (jobId: string, signal?: AbortSignal) => (await getPreviewUrl(jobId, signal)).url, [])

  const poll = (jobId: string, requestMode: AccompanimentMode, range: Range, ctrl: AbortController) => {
    timerRef.current = setTimeout(async () => {
      timerRef.current = null
      if (disposed.current || ctrl.signal.aborted) return
      try {
        const job = (await listJobs(productionId, ctrl.signal)).find((j) => j.id === jobId)
        if (disposed.current || ctrl.signal.aborted) return
        setOffline(false)
        if (!job) {
          setPhase('failed')
          setAlert('Задание рендера не найдено')
          return
        }
        if (isActiveJob(job)) {
          setProgress(job.progress)
          poll(jobId, requestMode, range, ctrl)
          return
        }
        if (job.status === 'cancelled') {
          setPhase('cancelled')
          setAlert('Рендер отменён')
          return
        }
        if (job.status !== 'succeeded') {
          setPhase('failed')
          setAlert(`Рендер не удался: ${job.error?.message ?? 'неизвестная ошибка'}`)
          return
        }
        setProgress(100)
        setPhase('loading-url')
        const url = await fetchPreviewUrl(jobId, ctrl.signal)
        if (disposed.current || ctrl.signal.aborted) return
        setRendered({ jobId, mode: requestMode, range, url })
        setAccompaniment(requestMode)
        setPhase('ready')
        beginSwitch() // a pending Original request must not replace this render
        load({ mode: requestMode, range }, url, 0, false)
      } catch (err) {
        if (isAbort(err) || disposed.current) return
        expireIf401(err)
        if (err instanceof ApiError && err.status === 401) {
          setPhase('failed')
          setAlert('Сессия истекла — войдите снова')
          return
        }
        // Offline or a transient error: keep the job and poll again.
        setOffline(true)
        poll(jobId, requestMode, range, ctrl)
      }
    }, pollMs)
  }

  const startRender = async () => {
    const range = formRange
    const requestMode = accompaniment
    const requestSoundFontId = soundFontId
    if (!range || (requestMode === 'synth' && !requestSoundFontId)) return
    ctrlRef.current?.abort()
    if (timerRef.current !== null) clearTimeout(timerRef.current)
    const ctrl = new AbortController()
    ctrlRef.current = ctrl
    setAlert(null)
    setOffline(false)
    if (dirty) {
      setPhase('saving')
      try {
        await saveNow()
      } catch {
        if (disposed.current) return
        setPhase('idle')
        setAlert('Сначала сохраните изменения: несохранённые правки не попадут в рендер')
        return
      }
    }
    const rev = typeof revisionRef.current === 'function' ? revisionRef.current() : revisionRef.current
    if (!rev) {
      setPhase('idle')
      setAlert('Нет сохранённой ревизии для рендера')
      return
    }
    setPhase('requesting')
    setProgress(0)
    try {
      const request: PreviewRequest = requestMode === 'synth'
        ? { start_ms: range.start, end_ms: range.end, accompaniment_mode: requestMode, soundfont_id: requestSoundFontId }
        : { start_ms: range.start, end_ms: range.end, accompaniment_mode: requestMode }
      const res = await requestPreview(rev, request, ctrl.signal)
      if (disposed.current || ctrl.signal.aborted) return
      setPhase('rendering')
      poll(res.job.id, requestMode, range, ctrl)
    } catch (err) {
      if (isAbort(err) || disposed.current) return
      expireIf401(err)
      setPhase('failed')
      setAlert(requestMessage(err))
    }
  }

  // ---- source switching ----

  const activeRange = rendered?.range ?? formRange

  const fetchSourceUrl = async (gen: number, signal: AbortSignal): Promise<string | null> => {
    try {
      const url = (await getSourceUrl(productionId, signal)).url
      if (!isCurrent(gen)) return null
      sourceUrlRef.current = url
      return url
    } catch (err) {
      if (isAbort(err) || !isCurrent(gen)) return null
      expireIf401(err)
      if (err instanceof ApiError && err.status === 404) setAlert('У постановки нет исходного файла — оригинал недоступен')
      else setAlert(requestMessage(err))
      return null
    }
  }

  const switchTo = async (next: Mode) => {
    const el = audioRef.current
    const matchingRendered = next !== 'original' && rendered?.mode === next ? rendered : null
    const range = next === 'original' ? activeRange : matchingRendered?.range ?? formRange
    if (!el || !range || next === mode) return
    const current = loadedRef.current
    const rel = current ? Math.max(0, relOf(el, current)) : 0
    const play = !el.paused
    const previous = mode
    const { gen, signal } = beginSwitch()
    // Reflect the choice at once; the media element keeps playing the old
    // source until an asynchronously fetched Original URL is known.
    setMode(next)
    let url: string | null
    if (next === 'original') url = sourceUrlRef.current ?? (await fetchSourceUrl(gen, signal))
    else url = matchingRendered?.url ?? null
    if (!isCurrent(gen)) return // a newer choice won meanwhile
    if (!url) {
      if (next === 'original') {
        setMode(previous)
        return
      }
      // An accompaniment that has not been rendered has no playable URL.
      // Never leave the previous mode's URL playing under the new selection.
      if (!el.paused) el.pause()
      loadedRef.current = null
      pendingRef.current = null
      el.removeAttribute('src')
      setMediaError(false)
      setLoadedVersion((v) => v + 1)
      clock.set(null)
      return
    }
    setAlert(null)
    load({ mode: next, range }, url, rel, play)
  }

  const selectAccompaniment = (next: AccompanimentMode) => {
    setAccompaniment(next)
    writeAccompanimentPreference(next)
    void switchTo(next)
  }

  const refreshUrl = async () => {
    const loaded = loadedRef.current
    if (!loaded) return
    const jobId = loaded.mode !== 'original' && rendered?.mode === loaded.mode ? rendered.jobId : null
    if (loaded.mode !== 'original' && !jobId) return
    const { gen, signal } = beginSwitch()
    try {
      const url = loaded.mode === 'original'
        ? (await getSourceUrl(productionId, signal)).url
        : await fetchPreviewUrl(jobId!, signal)
      if (!isCurrent(gen)) return
      if (loaded.mode === 'original') sourceUrlRef.current = url
      else if (jobId) setRendered((current) => current?.jobId === jobId ? { ...current, url } : current)
      load(loaded, url, errorRelRef.current, false)
    } catch (err) {
      if (isAbort(err) || !isCurrent(gen)) return
      expireIf401(err)
      setAlert(requestMessage(err))
    }
  }

  const busy = phase === 'saving' || phase === 'requesting' || phase === 'rendering' || phase === 'loading-url'
  const canRender = !!formRange && (accompaniment === 'demucs_no_vocals' || !!soundFontId) && !busy
  const loaded = loadedRef.current

  return (
    <div className="preview-panel">
      <div className="preview-form">
        {accompaniment === 'synth' && (
          <div className="field">
            <label htmlFor={`${ids}-sf`}>SoundFont</label>
            <select id={`${ids}-sf`} value={soundFontId} onChange={(e) => setSoundFontId(e.target.value)} disabled={!soundFonts?.length}>
              <option value="">{soundFonts?.length === 0 ? 'Нет загруженных SoundFont' : 'Выберите SoundFont'}</option>
              {soundFonts?.map((sf) => (
                <option key={sf.id} value={sf.id}>
                  {sf.name} {sf.version}
                </option>
              ))}
            </select>
            {sfError && <span className="field-error">Не удалось загрузить список SoundFont</span>}
          </div>
        )}
        <div className="field">
          <label htmlFor={`${ids}-start`}>Начало фрагмента, с</label>
          <input id={`${ids}-start`} type="number" inputMode="decimal" min={0} step={0.1} value={startText} onChange={(e) => setStartText(e.target.value)} />
        </div>
        <div className="field">
          <label htmlFor={`${ids}-end`}>Конец фрагмента, с</label>
          <input id={`${ids}-end`} type="number" inputMode="decimal" min={0} step={0.1} value={endText} onChange={(e) => setEndText(e.target.value)} />
        </div>
        <button type="button" onClick={() => void startRender()} disabled={!canRender}>
          Отрендерить фрагмент
        </button>
      </div>
      {typeof parsed === 'string' && <p className="field-error">{parsed}</p>}
      <p className="muted">Рендер — до 30 секунд. Несохранённые правки сначала сохраняются; рендерится сохранённая ревизия.</p>

      <div role="status" aria-live="polite" className="preview-status">
        {phase === 'saving' && 'Сохранение правок перед рендером…'}
        {phase === 'requesting' && 'Запрос рендера…'}
        {phase === 'rendering' && (
          <>
            Рендер фрагмента… {progress}%{' '}
            <progress aria-label="Рендер фрагмента" max={100} value={progress} aria-valuenow={progress} aria-valuemin={0} aria-valuemax={100} />
          </>
        )}
        {phase === 'loading-url' && 'Получение ссылки на аудио…'}
        {offline && ' Нет связи с сервером — повторяем проверку статуса.'}
        {rendered && phase === 'ready' && `Готов фрагмент ${seconds(rendered.range.start)}–${seconds(rendered.range.end)} с.`}
      </div>
      {alert && (
        <div className="field-error" role="alert">
          {alert}{' '}
          {(phase === 'failed' || phase === 'cancelled') && (
            <button type="button" onClick={() => void startRender()} disabled={!canRender}>
              Отрендерить заново
            </button>
          )}
        </div>
      )}

      <fieldset className="preview-source">
        <legend>Источник звука</legend>
        <label className="inline-field">
          <input type="radio" name={`${ids}-mode`} checked={mode === 'synth'} onChange={() => selectAccompaniment('synth')} />
          {accompanimentLabels.synth}
        </label>
        <label className="inline-field">
          <input type="radio" name={`${ids}-mode`} checked={mode === 'demucs_no_vocals'} onChange={() => selectAccompaniment('demucs_no_vocals')} />
          {accompanimentLabels.demucs_no_vocals}
        </label>
        <label className="inline-field">
          <input type="radio" name={`${ids}-mode`} checked={mode === 'original'} disabled={!activeRange} onChange={() => void switchTo('original')} />
          Оригинал с вокалом
        </label>
      </fieldset>
      {/* The only media element: the timing source for playhead and captions. */}
      <audio ref={audioRef} controls preload="metadata" className="preview-audio" />
      {loaded && <Position range={loaded.range} onSeek={seekRel} />}
      {mediaError && (
        <div className="field-error" role="alert">
          Не удалось загрузить аудио — ссылка могла истечь.{' '}
          <button type="button" onClick={() => void refreshUrl()}>
            Обновить ссылку
          </button>
        </div>
      )}
    </div>
  )
}

function Position({ range, onSeek }: { range: Range; onSeek(relSec: number): void }) {
  const id = useId()
  const len = range.end - range.start
  const rel = useMediaTime((ms) => (ms === null ? 0 : Math.min(len, Math.max(0, ms - range.start))))
  return (
    <div className="field preview-position">
      <label htmlFor={id}>Позиция во фрагменте, мс</label>
      <input id={id} type="range" min={0} max={len} step={10} value={rel} onChange={(e) => onSeek(Number(e.target.value) / 1000)} />
      <span className="muted">
        {seconds(range.start + rel)} с (фрагмент {seconds(range.start)}–{seconds(range.end)} с)
      </span>
    </div>
  )
}
