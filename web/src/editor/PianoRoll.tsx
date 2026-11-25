import { useCallback, useEffect, useId, useMemo, useRef, useState, type KeyboardEvent, type PointerEvent } from 'react'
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
}

const DEFAULT_ROW = 12
const BASE_PX_PER_MS = 0.1
const CANVAS_HEIGHT = 420
const KEY_STEP_MS = 10

/** Opening view: start of the song, vertically centred on the track's pitch range (C4 if empty). */
function initialView(notes: readonly Note[]): Viewport {
  const pitches = notes.map((n) => n.pitch)
  const centre = pitches.length ? (Math.min(...pitches) + Math.max(...pitches)) / 2 : 60
  return { pxPerMs: BASE_PX_PER_MS, rowHeight: DEFAULT_ROW, scrollX: 0, scrollY: (PITCHES - 1 - centre) * DEFAULT_ROW - CANVAS_HEIGHT / 2 }
}
const BLACK_KEYS = new Set([1, 3, 6, 8, 10])

const COLORS = {
  white: '#1f1d2c',
  black: '#191723',
  rowLine: '#2a2739',
  beat: '#3a3552',
  bar: '#5a5378',
  note: '#f2b84b',
  noteBorder: '#1b1406',
  selected: '#9fc5ff',
  other: '#8b84a8',
}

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
export function PianoRoll({ score, activeTrackId, selection, onSelect, dispatch, soloed, initialViewport }: PianoRollProps) {
  const containerRef = useRef<HTMLDivElement>(null)
  const canvasRef = useRef<HTMLCanvasElement>(null)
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
  useEffect(() => {
    const canvas = canvasRef.current
    if (!canvas) return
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
    canvas.addEventListener('wheel', onWheel, { passive: false })
    return () => canvas.removeEventListener('wheel', onWheel)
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
      ctx.fillStyle = BLACK_KEYS.has(p % 12) ? COLORS.black : COLORS.white
      ctx.fillRect(0, y, width, vp.rowHeight)
      ctx.fillStyle = COLORS.rowLine
      ctx.fillRect(0, y + vp.rowHeight - (p % 12 === 0 ? 1 : 0.5), width, p % 12 === 0 ? 1 : 0.5)
    }
    const beats = beatTimes(score)
    beats.forEach((ms, i) => {
      const x = msToX(ms, vp)
      if (x < -1 || x > width + 1) return
      ctx.fillStyle = i % 4 === 0 ? COLORS.bar : COLORS.beat
      ctx.fillRect(Math.round(x), 0, 1, CANVAS_HEIGHT)
    })
    const endX = msToX(score.duration_ms, vp)
    if (endX < width) {
      ctx.fillStyle = 'rgba(0,0,0,0.45)'
      ctx.fillRect(endX, 0, width - endX, CANVAS_HEIGHT)
    }

    const audible = (id: string, muted: boolean) => !muted && (soloed.size === 0 || soloed.has(id))
    for (const t of score.tracks) {
      if (t.id === activeTrackId) continue
      ctx.globalAlpha = audible(t.id, t.muted) ? 0.35 : 0.12
      ctx.fillStyle = COLORS.other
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
        ctx.fillStyle = selectedIds.has(n.id) ? COLORS.selected : COLORS.note
        ctx.fillRect(r.x, r.y + 1, r.w, r.h - 2)
        ctx.globalAlpha = trackAlpha
        ctx.strokeStyle = COLORS.noteBorder
        ctx.lineWidth = 1
        ctx.strokeRect(r.x + 0.5, r.y + 1.5, Math.max(1, r.w - 1), r.h - 3)
      }
    }
    ctx.globalAlpha = 1
  }, [score, track, notes, vp, width, selectedIds, drag, activeTrackId, soloed])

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
    <section className="piano-roll" aria-label="Пианоролл">
      <div className="roll-toolbar">
        <button type="button" onClick={() => zoom(0.8)} aria-label="Уменьшить масштаб" disabled={vp.pxPerMs <= 0.01}>
          −
        </button>
        <span className="muted">Масштаб: {Math.round((vp.pxPerMs / BASE_PX_PER_MS) * 100)}%</span>
        <button type="button" onClick={() => zoom(1.25)} aria-label="Увеличить масштаб" disabled={vp.pxPerMs >= 2}>
          +
        </button>
        <label className="roll-scroll">
          <span>Время</span>
          <input
            type="range" min={0} max={maxX} value={Math.round(vp.scrollX)} disabled={maxX === 0} aria-label="Прокрутка по времени"
            onChange={(e) => setViewport({ ...vp, scrollX: Number(e.target.value) })}
          />
        </label>
        <label className="roll-scroll">
          <span>Высота</span>
          <input
            type="range" min={0} max={maxY} value={maxY - Math.round(vp.scrollY)} disabled={maxY === 0} aria-label="Прокрутка по высоте"
            onChange={(e) => setViewport({ ...vp, scrollY: maxY - Number(e.target.value) })}
          />
        </label>
      </div>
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
      <p id={hintId} className="muted roll-hint">
        Двойной щелчок — новая нота; перетаскивание — перенос, правый край — длительность; Shift+щелчок — добавить к выделению.
        С клавиатуры: [ и ] — предыдущая/следующая нота, ↑/↓ — высота (Shift — октава), ←/→ — сдвиг на {KEY_STEP_MS} мс,
        Shift+←/→ — длительность, Delete — удалить, Ctrl+Z / Ctrl+Shift+Z — отмена/повтор.
      </p>
    </section>
  )
}

/** The shared media position (see mediaClock.ts) as a line over the roll; drawn without repainting the canvas. */
function Playhead({ viewport, width }: { viewport: Viewport; width: number }) {
  const ms = useMediaTime((t) => t)
  if (ms === null) return null
  const x = msToX(ms, viewport)
  if (x < 0 || x > width) return null
  return <span className="roll-playhead" data-testid="piano-playhead" data-ms={ms} style={{ transform: `translateX(${x}px)` }} aria-hidden="true" />
}
