import { useCallback, useEffect, useId, useMemo, useRef, useState, type KeyboardEvent, type PointerEvent, type ReactNode } from 'react'
import {
  clampViewport,
  contentSize,
  hitTest,
  msToX,
  noteRect,
  pitchToY,
  PITCHES,
  xToMs,
  yToPitch,
  zoomAt,
  type Viewport,
} from './geometry'
import { useMediaTime } from './mediaClock'
import { useRollColors, type RollColors } from './rollColors'
import { BEATS_PER_BAR, octaveLabels, rulerLabels } from './rollMarks'
import { beatLengthAt, beatTimes, newId, type NoteRef, type ScoreAction } from './scoreReducer'
import type { Note, Score } from './types'

export interface PianoRollProps {
  score: Score
  activeTrackId: string
  selection: NoteRef[]
  onSelect(selection: NoteRef[]): void
  dispatch(action: ScoreAction): void
  /** Ephemeral solo set; when non-empty, other tracks are drawn as silent. */
  soloed: ReadonlySet<string>
  initialViewport?: Viewport
  /** Editing buttons shown at the start of the roll toolbar. */
  tools?: ReactNode
}

const DEFAULT_ROW = 12
const BASE_PX_PER_MS = 0.1
const CANVAS_HEIGHT = 520
const KEYS_WIDTH = 48
const RULER_HEIGHT = 22
const KEY_STEP_MS = 10

/** Opening view: start of the song, vertically centred on the track's pitch range (C4 if empty). */
function initialView(notes: readonly Note[]): Viewport {
  const pitches = notes.map((n) => n.pitch)
  const centre = pitches.length ? (Math.min(...pitches) + Math.max(...pitches)) / 2 : 60
  return { pxPerMs: BASE_PX_PER_MS, rowHeight: DEFAULT_ROW, scrollX: 0, scrollY: (PITCHES - 1 - centre) * DEFAULT_ROW - CANVAS_HEIGHT / 2 }
}
const BLACK_KEYS = new Set([1, 3, 6, 8, 10])

type Drag = {
  noteId: string
  mode: 'move' | 'resize'
  originX: number
  originY: number
  note: Note
  pointerId: number
  /** The note as it would be after dropping now. */
  preview: Note
}

const sameRef = (a: NoteRef, b: NoteRef) => a.trackId === b.trackId && a.noteId === b.noteId

/**
 * Canvas piano roll for the active track: grid and notes are drawn on a
 * canvas sized to its container; scroll and zoom are a Viewport (see
 * geometry.ts). Pointer drags are previewed locally and dispatched as one
 * edit on release, so a drag is a single undo step.
 */
export function PianoRoll({ score, activeTrackId, selection, onSelect, dispatch, soloed, initialViewport, tools }: PianoRollProps) {
  const containerRef = useRef<HTMLDivElement>(null)
  const canvasRef = useRef<HTMLCanvasElement>(null)
  const keysRef = useRef<HTMLCanvasElement>(null)
  const rulerRef = useRef<HTMLCanvasElement>(null)
  const sectionRef = useRef<HTMLElement>(null)
  const colors = useRollColors(sectionRef)
  const hintId = useId()
  const [width, setWidth] = useState(800)
  const [rawViewport, setViewport] = useState<Viewport>(
    () => initialViewport ?? initialView(score.tracks.find((t) => t.id === activeTrackId)?.notes ?? []),
  )
  const [drag, setDrag] = useState<Drag | null>(null)
  const dragRef = useRef<Drag | null>(null)
  const size = useMemo(() => ({ width, height: CANVAS_HEIGHT }), [width])
  const vp = useMemo(() => clampViewport(rawViewport, score.duration_ms, size), [rawViewport, score.duration_ms, size])
  const vpRef = useRef(vp)
  vpRef.current = vp

  const track = score.tracks.find((t) => t.id === activeTrackId)
  const notes = useMemo(() => track?.notes ?? [], [track])
  const ordered = useMemo(() => notes.slice().sort((a, b) => a.start_ms - b.start_ms || a.pitch - b.pitch), [notes])
  const beats = useMemo(() => beatTimes(score), [score])
  const selectedIds = useMemo(
    () => new Set(selection.filter((r) => r.trackId === activeTrackId).map((r) => r.noteId)),
    [selection, activeTrackId],
  )

  // Track the container width.
  useEffect(() => {
    const el = containerRef.current
    if (!el || typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(([entry]) => setWidth(Math.max(200, Math.floor(entry.contentRect.width))))
    ro.observe(el)
    return () => ro.disconnect()
  }, [])

  // Wheel scrolls (Shift: horizontal) and Ctrl/Cmd+wheel zooms. Registered
  // natively because React wheel listeners are passive.
  // Also over the keyboard and ruler, so the page does not scroll under the roll's edges.
  useEffect(() => {
    const canvas = canvasRef.current
    if (!canvas) return
    const targets = [canvas, keysRef.current, rulerRef.current].filter((el): el is HTMLCanvasElement => el !== null)
    const onWheel = (ev: WheelEvent) => {
      ev.preventDefault()
      if (ev.ctrlKey || ev.metaKey) {
        const x = ev.clientX - canvas.getBoundingClientRect().left
        setViewport((v) => zoomAt(v, ev.deltaY < 0 ? 1.25 : 0.8, x))
      } else if (ev.shiftKey) {
        setViewport((v) => ({ ...v, scrollX: v.scrollX + (ev.deltaY || ev.deltaX) }))
      } else {
        setViewport((v) => ({ ...v, scrollX: v.scrollX + ev.deltaX, scrollY: v.scrollY + ev.deltaY }))
      }
    }
    for (const el of targets) el.addEventListener('wheel', onWheel, { passive: false })
    return () => {
      for (const el of targets) el.removeEventListener('wheel', onWheel)
    }
  }, [])

  // Scrolls so a note chosen from the keyboard is visible.
  const reveal = (n: Note) => {
    const v = vpRef.current
    const r = noteRect(n, v)
    const offX = r.x < 0 || r.x > width - 20
    const offY = r.y < 0 || r.y > CANVAS_HEIGHT - v.rowHeight
    if (!offX && !offY) return
    setViewport({
      ...v,
      scrollX: offX ? n.start_ms * v.pxPerMs - width / 4 : v.scrollX,
      scrollY: offY ? (PITCHES - 1 - n.pitch) * v.rowHeight - CANVAS_HEIGHT / 2 : v.scrollY,
    })
  }

  // Draw.
  useEffect(() => {
    const canvas = canvasRef.current
    const ctx = canvas?.getContext('2d')
    if (!canvas || !ctx) return
    const dpr = window.devicePixelRatio || 1
    canvas.width = Math.round(width * dpr)
    canvas.height = Math.round(CANVAS_HEIGHT * dpr)
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0)
    ctx.clearRect(0, 0, width, CANVAS_HEIGHT)

    const top = yToPitch(0, vp)
    const bottom = yToPitch(CANVAS_HEIGHT, vp)
    for (let p = bottom; p <= top; p++) {
      const y = pitchToY(p, vp)
      ctx.fillStyle = BLACK_KEYS.has(p % 12) ? colors.black : colors.white
      ctx.fillRect(0, y, width, vp.rowHeight)
      ctx.fillStyle = p % 12 === 0 ? colors.octaveLine : colors.rowLine
      ctx.fillRect(0, y + vp.rowHeight - (p % 12 === 0 ? 1 : 0.5), width, p % 12 === 0 ? 1 : 0.5)
    }
    beats.forEach((ms, i) => {
      const x = msToX(ms, vp)
      if (x < -1 || x > width + 1) return
      ctx.fillStyle = i % BEATS_PER_BAR === 0 ? colors.bar : colors.beat
      ctx.fillRect(Math.round(x), 0, 1, CANVAS_HEIGHT)
    })
    const endX = msToX(score.duration_ms, vp)
    if (endX < width) {
      ctx.fillStyle = colors.outside
      ctx.fillRect(endX, 0, width - endX, CANVAS_HEIGHT)
    }

    const audible = (id: string, muted: boolean) => !muted && (soloed.size === 0 || soloed.has(id))
    for (const t of score.tracks) {
      if (t.id === activeTrackId) continue
      ctx.globalAlpha = audible(t.id, t.muted) ? 0.35 : 0.12
      ctx.fillStyle = colors.other
      for (const n of t.notes) {
        const r = noteRect(n, vp)
        if (r.x + r.w < 0 || r.x > width || r.y + r.h < 0 || r.y > CANVAS_HEIGHT) continue
        ctx.fillRect(r.x, r.y + 1, r.w, r.h - 2)
      }
    }
    if (track) {
      const trackAlpha = audible(track.id, track.muted) ? 1 : 0.5
      for (const original of notes) {
        const n = drag?.noteId === original.id ? drag.preview : original
        const r = noteRect(n, vp)
        if (r.x + r.w < 0 || r.x > width || r.y + r.h < 0 || r.y > CANVAS_HEIGHT) continue
        ctx.globalAlpha = trackAlpha * (0.45 + (0.55 * n.velocity) / 127)
        ctx.fillStyle = selectedIds.has(n.id) ? colors.selected : colors.note
        ctx.fillRect(r.x, r.y + 1, r.w, r.h - 2)
        ctx.globalAlpha = trackAlpha
        ctx.strokeStyle = colors.noteBorder
        ctx.lineWidth = 1
        ctx.strokeRect(r.x + 0.5, r.y + 1.5, Math.max(1, r.w - 1), r.h - 3)
      }
    }
    ctx.globalAlpha = 1
  }, [score, beats, track, notes, vp, width, selectedIds, drag, activeTrackId, soloed, colors])

  // Pitch of the single selected note (following a drag), highlighted on the keyboard.
  const activePitch = useMemo(() => {
    if (selectedIds.size !== 1) return null
    const [id] = selectedIds
    if (drag?.noteId === id) return drag.preview.pitch
    return notes.find((n) => n.id === id)?.pitch ?? null
  }, [selectedIds, notes, drag])

  // Keyboard strip with octave labels, following the roll's vertical scroll.
  useEffect(() => {
    const canvas = keysRef.current
    const ctx = canvas?.getContext('2d')
    if (canvas && ctx) drawKeys(ctx, canvas, vp, colors, activePitch)
  }, [vp, colors, activePitch])

  // Bar ruler, following the roll's horizontal scroll and zoom.
  useEffect(() => {
    const canvas = rulerRef.current
    const ctx = canvas?.getContext('2d')
    if (canvas && ctx) drawRuler(ctx, canvas, beats, vp, width, score.duration_ms, colors)
  }, [beats, score.duration_ms, vp, width, colors])

  const local = (ev: { clientX: number; clientY: number }) => {
    const rect = canvasRef.current!.getBoundingClientRect()
    return { x: ev.clientX - rect.left, y: ev.clientY - rect.top }
  }

  const onPointerDown = (ev: PointerEvent<HTMLCanvasElement>) => {
    if (ev.button !== 0) return
    const { x, y } = local(ev)
    // Keyboard shortcuts need focus; never scroll the page under the pointer.
    canvasRef.current?.focus({ preventScroll: true })
    const hit = track ? hitTest(notes, x, y, vp) : null
    if (!hit) {
      if (!ev.shiftKey) onSelect([])
      return
    }
    const ref = { trackId: activeTrackId, noteId: hit.noteId }
    if (ev.shiftKey) {
      onSelect(selection.some((r) => sameRef(r, ref)) ? selection.filter((r) => !sameRef(r, ref)) : [...selection, ref])
      return
    }
    if (!selection.some((r) => sameRef(r, ref))) onSelect([ref])
    const note = notes.find((n) => n.id === hit.noteId)!
    const next: Drag = {
      noteId: hit.noteId, mode: hit.part === 'end' ? 'resize' : 'move', originX: x, originY: y, note, pointerId: ev.pointerId, preview: note,
    }
    try {
      canvasRef.current?.setPointerCapture?.(ev.pointerId)
    } catch {
      // Capture is best effort (e.g. synthetic events).
    }
    dragRef.current = next
    setDrag(next)
  }

  const onPointerMove = (ev: PointerEvent<HTMLCanvasElement>) => {
    const d = dragRef.current
    const canvas = canvasRef.current
    const { x, y } = local(ev)
    if (!d) {
      const hover = track ? hitTest(notes, x, y, vp) : null
      if (canvas) canvas.style.cursor = hover ? (hover.part === 'end' ? 'ew-resize' : 'grab') : 'crosshair'
      return
    }
    const dMs = Math.round((x - d.originX) / vp.pxPerMs)
    let preview: Note
    if (d.mode === 'move') {
      const dur = d.note.duration_ms
      preview = {
        ...d.note,
        pitch: Math.min(127, Math.max(0, d.note.pitch - Math.round((y - d.originY) / vp.rowHeight))),
        start_ms: Math.min(score.duration_ms - dur, Math.max(0, d.note.start_ms + dMs)),
      }
    } else {
      preview = { ...d.note, duration_ms: Math.min(score.duration_ms - d.note.start_ms, Math.max(1, d.note.duration_ms + dMs)) }
    }
    const next = { ...d, preview }
    dragRef.current = next
    setDrag(next)
  }

  const endDrag = (commit: boolean) => {
    const d = dragRef.current
    dragRef.current = null
    setDrag(null)
    if (!d) return
    try {
      canvasRef.current?.releasePointerCapture?.(d.pointerId)
    } catch {
      // Already released.
    }
    if (!commit) return
    const p = d.preview
    if (d.mode === 'move' && (p.pitch !== d.note.pitch || p.start_ms !== d.note.start_ms)) {
      dispatch({ type: 'note/moved', trackId: activeTrackId, noteId: d.noteId, pitch: p.pitch, startMs: p.start_ms })
    } else if (d.mode === 'resize' && p.duration_ms !== d.note.duration_ms) {
      dispatch({ type: 'note/resized', trackId: activeTrackId, noteId: d.noteId, durationMs: p.duration_ms })
    }
  }

  const onDoubleClick = (ev: { clientX: number; clientY: number }) => {
    if (!track) return
    const { x, y } = local(ev)
    if (hitTest(notes, x, y, vp)) return
    const startMs = xToMs(x, vp)
    if (startMs >= score.duration_ms) return
    const id = newId()
    dispatch({
      type: 'note/added',
      trackId: activeTrackId,
      note: { id, pitch: yToPitch(y, vp), start_ms: startMs, duration_ms: beatLengthAt(score, startMs), velocity: 100 },
    })
    onSelect([{ trackId: activeTrackId, noteId: id }])
  }

  const onKeyDown = (ev: KeyboardEvent<HTMLCanvasElement>) => {
    if (ev.ctrlKey || ev.metaKey || ev.altKey) return
    const single = selection.length === 1 ? notes.find((n) => n.id === selection[0].noteId && selection[0].trackId === activeTrackId) : undefined
    const handled = (() => {
      switch (ev.key) {
        case 'Delete':
        case 'Backspace':
          if (selection.length === 0) return false
          dispatch({ type: 'notes/deleted', notes: selection })
          onSelect([])
          return true
        case 'Escape':
          onSelect([])
          return true
        case ']':
        case '[': {
          if (ordered.length === 0) return false
          const at = single ? ordered.findIndex((n) => n.id === single.id) : -1
          const idx = at < 0 ? 0 : Math.min(ordered.length - 1, Math.max(0, at + (ev.key === ']' ? 1 : -1)))
          onSelect([{ trackId: activeTrackId, noteId: ordered[idx].id }])
          reveal(ordered[idx])
          return true
        }
        case 'ArrowUp':
        case 'ArrowDown': {
          if (!single) return false
          const step = (ev.shiftKey ? 12 : 1) * (ev.key === 'ArrowUp' ? 1 : -1)
          dispatch({ type: 'note/moved', trackId: activeTrackId, noteId: single.id, pitch: single.pitch + step, startMs: single.start_ms })
          return true
        }
        case 'ArrowLeft':
        case 'ArrowRight': {
          if (!single) return false
          const step = KEY_STEP_MS * (ev.key === 'ArrowRight' ? 1 : -1)
          if (ev.shiftKey) {
            dispatch({ type: 'note/resized', trackId: activeTrackId, noteId: single.id, durationMs: single.duration_ms + step })
          } else {
            dispatch({ type: 'note/moved', trackId: activeTrackId, noteId: single.id, pitch: single.pitch, startMs: single.start_ms + step })
          }
          return true
        }
        default:
          return false
      }
    })()
    if (handled) {
      ev.preventDefault()
      ev.stopPropagation()
    }
  }

  const zoom = useCallback((factor: number) => setViewport((v) => zoomAt(v, factor, 0)), [])
  const content = contentSize(score.duration_ms, vp)
  const maxX = Math.max(0, Math.round(content.width - width))
  const maxY = Math.max(0, Math.round(content.height - CANVAS_HEIGHT))

  return (
    <section ref={sectionRef} className="piano-roll" aria-label="Пианоролл">
      <div className="roll-toolbar">
        {tools}
        {tools && <span className="toolbar-sep" aria-hidden="true" />}
        <div className="roll-zoom" role="group" aria-label="Масштаб">
          <button type="button" onClick={() => zoom(0.8)} aria-label="Уменьшить масштаб" disabled={vp.pxPerMs <= 0.01}>
            −
          </button>
          <span className="muted roll-zoom-value">{Math.round((vp.pxPerMs / BASE_PX_PER_MS) * 100)}%</span>
          <button type="button" onClick={() => zoom(1.25)} aria-label="Увеличить масштаб" disabled={vp.pxPerMs >= 2}>
            +
          </button>
        </div>
        <div className="roll-scrolls">
          <label className="roll-scroll">
            <span className="muted">Время</span>
            <input
              type="range" min={0} max={maxX} value={Math.round(vp.scrollX)} disabled={maxX === 0} aria-label="Прокрутка по времени"
              onChange={(e) => setViewport({ ...vp, scrollX: Number(e.target.value) })}
            />
          </label>
          <label className="roll-scroll">
            <span className="muted">Высота</span>
            <input
              type="range" min={0} max={maxY} value={maxY - Math.round(vp.scrollY)} disabled={maxY === 0} aria-label="Прокрутка по высоте"
              onChange={(e) => setViewport({ ...vp, scrollY: maxY - Number(e.target.value) })}
            />
          </label>
        </div>
      </div>
      <div className="roll-frame" style={{ gridTemplateColumns: `${KEYS_WIDTH}px minmax(0, 1fr)`, gridTemplateRows: `${RULER_HEIGHT}px ${CANVAS_HEIGHT}px` }}>
        <span className="roll-corner" aria-hidden="true" />
        <canvas ref={rulerRef} className="roll-ruler" data-testid="roll-ruler" style={{ width: '100%', height: RULER_HEIGHT }} aria-hidden="true" />
        <canvas ref={keysRef} className="roll-keys" data-testid="roll-keys" style={{ width: KEYS_WIDTH, height: CANVAS_HEIGHT }} aria-hidden="true" />
        <div ref={containerRef} className="roll-canvas-wrap">
          <canvas
            ref={canvasRef}
            className="roll-canvas"
            style={{ width: '100%', height: CANVAS_HEIGHT }}
            tabIndex={0}
            role="application"
            aria-label={`Пианоролл дорожки «${track?.name ?? '—'}»`}
            aria-describedby={hintId}
            onPointerDown={onPointerDown}
            onPointerMove={onPointerMove}
            onPointerUp={() => endDrag(true)}
            onPointerCancel={() => endDrag(false)}
            onLostPointerCapture={() => dragRef.current && endDrag(true)}
            onDoubleClick={onDoubleClick}
            onKeyDown={onKeyDown}
          />
          <Playhead viewport={vp} width={width} />
        </div>
      </div>
      <details className="roll-help">
        <summary className="muted">Подсказки по управлению</summary>
        <p id={hintId} className="muted roll-hint">
          Двойной щелчок — новая нота; перетаскивание — перенос, правый край — длительность; Shift+щелчок — добавить к выделению.
          С клавиатуры: [ и ] — предыдущая/следующая нота, ↑/↓ — высота (Shift — октава), ←/→ — сдвиг на {KEY_STEP_MS} мс,
          Shift+←/→ — длительность, Delete — удалить, Ctrl+Z / Ctrl+Shift+Z — отмена/повтор.
        </p>
      </details>
    </section>
  )
}

/** Sizes a canvas for the device pixel ratio and clears it; drawing then uses CSS pixels. */
function prepare(ctx: CanvasRenderingContext2D, canvas: HTMLCanvasElement, width: number, height: number) {
  const dpr = window.devicePixelRatio || 1
  canvas.width = Math.round(width * dpr)
  canvas.height = Math.round(height * dpr)
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0)
  ctx.clearRect(0, 0, width, height)
}

const BLACK_KEY_LENGTH = 0.62

function drawKeys(ctx: CanvasRenderingContext2D, canvas: HTMLCanvasElement, vp: Viewport, colors: RollColors, activePitch: number | null) {
  prepare(ctx, canvas, KEYS_WIDTH, CANVAS_HEIGHT)
  const top = yToPitch(0, vp)
  const bottom = yToPitch(CANVAS_HEIGHT, vp)
  for (let p = bottom; p <= top; p++) {
    const y = pitchToY(p, vp)
    if (p === activePitch) {
      ctx.fillStyle = colors.keyActive
      ctx.fillRect(0, y, KEYS_WIDTH, vp.rowHeight)
    } else {
      ctx.fillStyle = colors.keyWhite
      ctx.fillRect(0, y, KEYS_WIDTH, vp.rowHeight)
      if (BLACK_KEYS.has(p % 12)) {
        ctx.fillStyle = colors.keyBlack
        ctx.fillRect(0, y, KEYS_WIDTH * BLACK_KEY_LENGTH, vp.rowHeight)
      }
    }
    const octave = p % 12 === 0
    ctx.fillStyle = colors.keyLine
    ctx.fillRect(0, y + vp.rowHeight - (octave ? 1 : 0.5), KEYS_WIDTH, octave ? 1 : 0.5)
  }
  ctx.fillStyle = colors.keyText
  ctx.font = `${Math.min(11, Math.max(8, vp.rowHeight - 1))}px system-ui, sans-serif`
  ctx.textAlign = 'right'
  ctx.textBaseline = 'middle'
  for (const l of octaveLabels(vp, CANVAS_HEIGHT)) ctx.fillText(l.label, KEYS_WIDTH - 4, l.y + vp.rowHeight / 2)
  ctx.fillStyle = colors.keyLine
  ctx.fillRect(KEYS_WIDTH - 1, 0, 1, CANVAS_HEIGHT)
}

function drawRuler(
  ctx: CanvasRenderingContext2D,
  canvas: HTMLCanvasElement,
  beats: readonly number[],
  vp: Viewport,
  width: number,
  durationMs: number,
  colors: RollColors,
) {
  prepare(ctx, canvas, width, RULER_HEIGHT)
  ctx.fillStyle = colors.rulerBg
  ctx.fillRect(0, 0, width, RULER_HEIGHT)
  beats.forEach((ms, i) => {
    const x = msToX(ms, vp)
    if (x < -1 || x > width + 1) return
    const bar = i % BEATS_PER_BAR === 0
    const h = bar ? RULER_HEIGHT * 0.6 : RULER_HEIGHT * 0.25
    ctx.fillStyle = bar ? colors.bar : colors.beat
    ctx.fillRect(Math.round(x), RULER_HEIGHT - h, 1, h)
  })
  const endX = msToX(durationMs, vp)
  if (endX < width) {
    ctx.fillStyle = colors.outside
    ctx.fillRect(endX, 0, width - endX, RULER_HEIGHT)
  }
  ctx.fillStyle = colors.rulerText
  ctx.font = '11px system-ui, sans-serif'
  ctx.textAlign = 'left'
  ctx.textBaseline = 'top'
  for (const l of rulerLabels(beats, vp, width)) ctx.fillText(l.label, Math.round(l.x) + 3, 3)
  ctx.fillStyle = colors.bar
  ctx.fillRect(0, RULER_HEIGHT - 1, width, 1)
}

/** The shared media position (see mediaClock.ts) as a line over the roll; drawn without repainting the canvas. */
function Playhead({ viewport, width }: { viewport: Viewport; width: number }) {
  const ms = useMediaTime((t) => t)
  if (ms === null) return null
  const x = msToX(ms, viewport)
  if (x < 0 || x > width) return null
  return <span className="roll-playhead" data-testid="piano-playhead" data-ms={ms} style={{ transform: `translateX(${x}px)` }} aria-hidden="true" />
}
