import { useCallback, useEffect, useId, useRef, useState, type ChangeEvent, type CSSProperties } from 'react'
import { ApiError, isAbort } from '../api/client'
import {
  completeCoverUpload,
  COVER_TYPES,
  listCovers,
  MAX_COVER_BYTES,
  putSource,
  requestCoverUpload,
  type ListedCover,
} from '../api/productions'
import { sourceLabel } from '../api/imageSearch'
import { refreshDelay } from '../api/signedUrl'
import { BackgroundSearch } from './BackgroundSearch'
import { rotateHue } from './coverColors'
import { TextField } from './fields'
import { COLOR_RE, validateVisualizer } from './lyricsReducer'
import type { Visualizer } from './types'

export interface VisualizerSettingsProps {
  productionId: string
  /** Shown in the preview card. */
  title: string
  /** Shown on the generated-cover preview; empty for none. */
  artist?: string
  visualizer: Visualizer
  onChange(next: Visualizer): void
}

const COVER_ERRORS: Record<string, string> = {
  invalid_image: 'Файл не является корректным изображением JPEG или PNG',
  image_too_large: 'Изображение слишком большое (не больше 8000×8000 пикселей)',
  content_type_mismatch: 'Тип файла не совпадает с заявленным',
  size_mismatch: 'Размер загруженного файла не совпадает с заявленным',
  object_changed: 'Файл изменился во время проверки — загрузите его ещё раз',
  object_missing: 'Загруженный файл не найден — загрузите его ещё раз',
  too_large: 'Обложка должна быть не больше 10 МБ',
}

function coverError(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.status === 0) return 'Нет связи с сервером — попробуйте ещё раз'
    if (err.status === 401) return 'Сессия истекла — войдите снова'
    return COVER_ERRORS[err.code] ?? err.message
  }
  return 'Не удалось загрузить обложку'
}

const mimeName = (mime: string) => (mime === 'image/png' ? 'PNG' : 'JPEG')

function withoutCover(v: Visualizer): Visualizer {
  const next = { ...v }
  delete next.cover_asset
  delete next.cover_style
  return next
}

function withImageStyle(v: Visualizer): Visualizer {
  const next = { ...v }
  delete next.cover_style
  return next
}

const HTTPS_RE = /^https:\/\//i

function SourceLine({ cover }: { cover: ListedCover }) {
  const src = cover.source
  if (!src) return null
  const text = [sourceLabel(src.source), src.title, src.credit].filter((p) => p.trim() !== '').join(' · ')
  return (
    <p className="cover-source muted">
      {text}
      {HTTPS_RE.test(src.landing_url) && (
        <>
          {' · '}
          <a href={src.landing_url} target="_blank" rel="noreferrer noopener">
            Источник
          </a>
        </>
      )}
    </p>
  )
}

/**
 * Package appearance stored in the revision's visualizer document (autosaved
 * with the revision): theme, exact #RRGGBB colours, wave visibility and an
 * optional cover asset uploaded through a server-issued ticket. Without a
 * cover the renderer generates the default one (gradient, song wave, title and
 * artist), previewed here approximately: the wave needs the rendered audio.
 */
export function VisualizerSettings({ productionId, title, artist = '', visualizer, onChange }: VisualizerSettingsProps) {
  const fileId = useId()
  const latest = useRef(visualizer)
  latest.current = visualizer
  const [covers, setCovers] = useState<ListedCover[] | null>(null)
  const [listError, setListError] = useState(false)
  const [upload, setUpload] = useState<{ state: 'idle' | 'uploading'; percent: number; error: string | null }>({ state: 'idle', percent: 0, error: null })
  const uploadCtrl = useRef<AbortController | null>(null)
  // Cover URLs are signed for a limited time. Every listing is a generation:
  // only the newest one may replace the list, so a slow older re-list can
  // never drop a cover that a newer listing (e.g. after an upload) added.
  const listGen = useRef(0)
  const refreshCtrl = useRef<AbortController | null>(null)
  const disposed = useRef(false)
  // One recovery re-list per broken preview; a successful load re-arms it.
  const imageRetried = useRef(false)
  const [imageBroken, setImageBroken] = useState(false)

  const loadCovers = useCallback(async (signal?: AbortSignal) => {
    const gen = ++listGen.current
    try {
      const items = await listCovers(productionId, signal)
      if (disposed.current || gen !== listGen.current) return
      setCovers(items)
      setListError(false)
    } catch (err) {
      if (!isAbort(err) && !disposed.current && gen === listGen.current) setListError(true)
    }
  }, [productionId])

  const refreshCovers = useCallback(() => {
    refreshCtrl.current?.abort()
    const ctrl = new AbortController()
    refreshCtrl.current = ctrl
    return loadCovers(ctrl.signal)
  }, [loadCovers])

  useEffect(() => {
    disposed.current = false
    const ctrl = new AbortController()
    void loadCovers(ctrl.signal)
    return () => {
      disposed.current = true
      ctrl.abort()
      uploadCtrl.current?.abort()
      refreshCtrl.current?.abort()
    }
  }, [loadCovers])

  const set = (patch: Partial<Visualizer>) => onChange({ ...latest.current, ...patch })
  const errors = validateVisualizer(visualizer)

  const onFile = async (ev: ChangeEvent<HTMLInputElement>) => {
    const file = ev.target.files?.[0]
    ev.target.value = ''
    if (!file) return
    if (!(COVER_TYPES as readonly string[]).includes(file.type)) {
      setUpload({ state: 'idle', percent: 0, error: 'Нужен файл JPEG или PNG' })
      return
    }
    if (file.size <= 0 || file.size > MAX_COVER_BYTES) {
      setUpload({ state: 'idle', percent: 0, error: 'Обложка должна быть не больше 10 МБ' })
      return
    }
    uploadCtrl.current?.abort()
    const ctrl = new AbortController()
    uploadCtrl.current = ctrl
    setUpload({ state: 'uploading', percent: 0, error: null })
    try {
      const ticket = await requestCoverUpload(productionId, { content_type: file.type, size: file.size }, ctrl.signal)
      await putSource(ticket, file, { signal: ctrl.signal, onProgress: (percent) => setUpload((u) => ({ ...u, percent })) })
      const res = await completeCoverUpload(productionId, ticket.key, ctrl.signal)
      await loadCovers(ctrl.signal)
      setUpload({ state: 'idle', percent: 100, error: null })
      onChange({ ...latest.current, cover_asset: res.cover.id })
    } catch (err) {
      if (isAbort(err)) return
      setUpload({ state: 'idle', percent: 0, error: coverError(err) })
    }
  }

  const selected = visualizer.cover_asset
  const overlay = visualizer.cover_style === 'overlay'
  const selectedCover = covers?.find((c) => c.id === selected)
  const selectedUrl = selectedCover?.url
  const selectedExpiry = selectedCover ? Date.parse(selectedCover.expires_at) : NaN

  // Re-list shortly before the selected cover's URL expires.
  useEffect(() => {
    if (!Number.isFinite(selectedExpiry)) return
    const timer = setTimeout(() => void refreshCovers(), refreshDelay(selectedExpiry - Date.now()))
    return () => clearTimeout(timer)
  }, [selectedUrl, selectedExpiry, refreshCovers])

  // A different cover chosen: its preview starts with a fresh recovery budget.
  useEffect(() => {
    imageRetried.current = false
    setImageBroken(false)
  }, [selected])

  const onImageError = () => {
    if (imageRetried.current) {
      setImageBroken(true)
      return
    }
    imageRetried.current = true
    void refreshCovers()
  }
  const onImageLoad = () => {
    imageRetried.current = false
    setImageBroken(false)
  }
  return (
    <div className="visualizer-settings">
      <fieldset className="theme-choice">
        <legend>Тема</legend>
        {(['dark', 'light'] as const).map((theme) => (
          <label key={theme} className="inline-field">
            <input type="radio" name={`theme-${fileId}`} checked={visualizer.theme === theme} onChange={() => set({ theme })} />
            {theme === 'dark' ? 'Тёмная' : 'Светлая'}
          </label>
        ))}
      </fieldset>
      <div className="color-fields">
        <ColorField label="Цвет фона" value={visualizer.background} onCommit={(background) => set({ background })} />
        <ColorField label="Цвет текста" value={visualizer.foreground} onCommit={(foreground) => set({ foreground })} />
      </div>
      <label className="inline-field">
        <input type="checkbox" checked={visualizer.show_wave} onChange={(e) => set({ show_wave: e.target.checked })} />
        Показывать волну
      </label>

      <fieldset className="cover-choice">
        <legend>Обложка</legend>
        <label className="inline-field">
          <input type="radio" name={`cover-${fileId}`} checked={!selected} onChange={() => onChange(withoutCover(latest.current))} />
          Сгенерированная обложка (по умолчанию)
        </label>
        {covers?.map((c, i) => (
          <div key={c.id} className="cover-entry">
            <label className="inline-field">
              <input type="radio" name={`cover-${fileId}`} checked={selected === c.id} onChange={() => set({ cover_asset: c.id })} />
              Обложка {i + 1} · {mimeName(c.mime)} · {c.width}×{c.height}
            </label>
            <SourceLine cover={c} />
          </div>
        ))}
        {selected && covers && !selectedCover && (
          <p className="muted">Выбрана обложка {selected}, недоступная для предпросмотра.</p>
        )}
        {listError && <p className="field-error">Не удалось загрузить список обложек.</p>}
        {selectedCover && imageBroken && (
          <p className="field-error">Не удалось показать обложку для предпросмотра — выбор сохранён, обновите страницу позже.</p>
        )}
        <div className="field">
          <label htmlFor={fileId}>Загрузить обложку (JPEG или PNG, до 10 МБ)</label>
          <input id={fileId} type="file" accept="image/jpeg,image/png" onChange={(e) => void onFile(e)} disabled={upload.state === 'uploading'} />
        </div>
        {upload.state === 'uploading' && (
          <p role="status">
            Загрузка обложки… {upload.percent}%
          </p>
        )}
        {upload.error && (
          <p className="field-error" role="alert">
            {upload.error}
          </p>
        )}
        <BackgroundSearch
          productionId={productionId}
          onPicked={async (id) => {
            // Select only once the list holds the new cover (no "unavailable" flash);
            // read the latest document after the wait so edits made meanwhile stay.
            await loadCovers()
            if (disposed.current) return
            onChange({ ...latest.current, cover_asset: id, cover_style: 'overlay' })
          }}
        />
      </fieldset>

      {selected && (
        <fieldset className="cover-style-choice">
          <legend>Изображение</legend>
          <label className="inline-field">
            <input type="radio" name={`cover-style-${fileId}`} checked={!overlay} onChange={() => onChange(withImageStyle(latest.current))} />
            Как есть
          </label>
          <label className="inline-field">
            <input type="radio" name={`cover-style-${fileId}`} checked={overlay} onChange={() => set({ cover_style: 'overlay' })} />
            С графикой
          </label>
        </fieldset>
      )}

      <div
        className={`visualizer-preview theme-${visualizer.theme}`}
        role="img"
        aria-label={`Предпросмотр оформления: ${title}`}
        style={COLOR_RE.test(visualizer.background) && COLOR_RE.test(visualizer.foreground) ? { background: visualizer.background, color: visualizer.foreground } : undefined}
      >
        {selectedCover && overlay ? (
          <span
            className="overlay-cover"
            aria-hidden="true"
            style={COLOR_RE.test(visualizer.background) ? ({ '--cover-bg': visualizer.background } as CSSProperties) : undefined}
          >
            <img src={selectedCover.url} alt="" onError={onImageError} onLoad={onImageLoad} />
            <span className="overlay-cover-scrim" />
            <span className="generated-cover-wave" />
            <span className="generated-cover-title">{title}</span>
            {artist.trim() && <span className="generated-cover-artist">{artist}</span>}
          </span>
        ) : selectedCover ? (
          <img src={selectedCover.url} alt="" onError={onImageError} onLoad={onImageLoad} />
        ) : (
          <span
            className="generated-cover"
            aria-hidden="true"
            style={
              COLOR_RE.test(visualizer.background)
                ? ({ '--cover-from': visualizer.background, '--cover-to': rotateHue(visualizer.background) } as CSSProperties)
                : undefined
            }
          >
            <span className="generated-cover-wave" />
            <span className="generated-cover-title">{title}</span>
            {artist.trim() && <span className="generated-cover-artist">{artist}</span>}
          </span>
        )}
        <span className="preview-title">{title}</span>
        {visualizer.show_wave && <span className="preview-wave" aria-hidden="true" />}
      </div>
      {(!selectedCover || overlay) && <p className="muted field-hint">Волна строится по звуку песни при сборке</p>}
      {errors.length > 0 && (
        <ul className="field-error">
          {errors.map((e) => (
            <li key={e.path}>
              {e.path}: {e.message}
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

function ColorField({ label, value, onCommit }: { label: string; value: string; onCommit(v: string): void }) {
  return (
    <div className="color-field">
      <TextField
        label={`${label} (#RRGGBB)`}
        value={value}
        onCommit={(raw) => {
          const v = raw.trim()
          if (!COLOR_RE.test(v)) return 'Цвет в формате #RRGGBB, например #1A2B3C'
          onCommit(v)
          return null
        }}
      />
      <input
        type="color"
        aria-label={`Выбрать: ${label.toLowerCase()}`}
        value={COLOR_RE.test(value) ? value.toLowerCase() : '#000000'}
        onChange={(e) => onCommit(e.target.value.toUpperCase())}
      />
    </div>
  )
}
