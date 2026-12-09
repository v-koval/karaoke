import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { useRef, useState } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { applyLyricsAction, createLyricsHistory, type LyricsAction, type LyricsResult } from './lyricsReducer'
import { LyricsTimeline } from './LyricsTimeline'
import { createMediaClock, MediaClockContext, type MediaClock } from './mediaClock'
import type { Lyrics } from './types'

const L1 = '219f3c3b-99b0-4970-a1ed-315f1630bb6b'
const L2 = '7c1d2e3f-4a5b-4c6d-8e7f-9a0b1c2d3e4f'

function lyrics(): Lyrics {
  return {
    schema_version: 1,
    duration_ms: 10000,
    language: 'ru',
    lines: [
      {
        id: L1, text: 'Раз два три', start_ms: 1000, end_ms: 4000, confidence: 0.9,
        words: [
          { text: 'Раз', start_ms: 1000, end_ms: 1800, confidence: 0.9 },
          { text: 'два', start_ms: 2000, end_ms: 2600, confidence: 0.4 },
          { text: 'три', start_ms: 3000, end_ms: 3900, confidence: 0.95 },
        ],
      },
      {
        id: L2, text: 'четыре пять', start_ms: 5000, end_ms: 7000, confidence: 0.3,
        words: [
          { text: 'четыре', start_ms: 5000, end_ms: 5900, confidence: 0.8 },
          { text: 'пять', start_ms: 6000, end_ms: 7000, confidence: 0.7 },
        ],
      },
    ],
  }
}

let clock: MediaClock
const spy = vi.fn<(a: LyricsAction) => void>()

function Harness({ initial = lyrics() }: { initial?: Lyrics }) {
  const ref = useRef(createLyricsHistory(initial))
  const [history, setHistory] = useState(ref.current)
  const [selected, setSelected] = useState(L1)
  const dispatch = (action: LyricsAction): LyricsResult => {
    spy(action)
    const res = applyLyricsAction(ref.current, action)
    ref.current = res.history
    setHistory(res.history)
    return res
  }
  return (
    <MediaClockContext.Provider value={clock}>
      <LyricsTimeline lyrics={history.present} selectedLineId={selected} onSelectLine={setSelected} dispatch={dispatch} />
      <output data-testid="doc">{JSON.stringify(history.present)}</output>
      {/* Stands in for the editor's delete button, used while a handle is dragged. */}
      <button type="button" onClick={() => dispatch({ type: 'word/delete', lineId: L1, index: 0 })}>
        test-delete-first-word
      </button>
    </MediaClockContext.Provider>
  )
}

const doc = (): Lyrics => JSON.parse(screen.getByTestId('doc').textContent!)
const slider = (name: string | RegExp) => screen.getByRole('slider', { name })

beforeEach(() => {
  clock = createMediaClock()
  spy.mockClear()
  // The detail track spans 1000 px; the view of line 1 is 0–5000 ms (5 ms per px).
  vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({
    left: 0, top: 0, right: 1000, bottom: 40, width: 1000, height: 40, x: 0, y: 0, toJSON: () => ({}),
  } as DOMRect)
  ;(HTMLElement.prototype as unknown as Record<string, unknown>).setPointerCapture = vi.fn()
  ;(HTMLElement.prototype as unknown as Record<string, unknown>).releasePointerCapture = vi.fn()
})
afterEach(() => {
  delete (HTMLElement.prototype as unknown as Record<string, unknown>).setPointerCapture
  delete (HTMLElement.prototype as unknown as Record<string, unknown>).releasePointerCapture
})

describe('LyricsTimeline overview', () => {
  it('places every line proportionally to the song duration and selects on click', () => {
    render(<Harness />)
    const overview = screen.getByRole('group', { name: 'Обзор строк' })
    const first = within(overview).getByRole('button', { name: /Строка 1: Раз два три/ })
    expect(first.style.left).toBe('10%')
    expect(first.style.width).toBe('30%')
    const second = within(overview).getByRole('button', { name: /Строка 2: четыре пять/ })
    expect(second.style.left).toBe('50%')
    expect(second).toHaveClass('low-confidence')
    expect(second).toHaveAccessibleName(/низкая уверенность/)
    fireEvent.click(second)
    expect(screen.getByRole('group', { name: 'Тайминг строки 2' })).toBeInTheDocument()
  })
})

describe('LyricsTimeline handles', () => {
  it('drags a line end with pointer capture and dispatches one clamped edit on release', () => {
    render(<Harness />)
    const end = slider('Конец строки')
    expect(end).toHaveAttribute('aria-valuenow', '4000')
    expect(end).toHaveAttribute('aria-valuemin', '3900')
    expect(end).toHaveAttribute('aria-valuemax', '5000')
    fireEvent.pointerDown(end, { clientX: 800, pointerId: 7, button: 0 })
    expect(HTMLElement.prototype.setPointerCapture).toHaveBeenCalledWith(7)
    fireEvent.pointerMove(end, { clientX: 900, pointerId: 7 })
    expect(end).toHaveAttribute('aria-valuenow', '4500')
    fireEvent.pointerMove(end, { clientX: 1100, pointerId: 7 }) // 5500 ms, past the next line
    expect(end).toHaveAttribute('aria-valuenow', '5000')
    expect(spy).not.toHaveBeenCalled()
    fireEvent.pointerUp(end, { clientX: 1100, pointerId: 7 })
    expect(spy).toHaveBeenCalledTimes(1)
    expect(spy).toHaveBeenCalledWith({ type: 'line/timing', lineId: L1, endMs: 5000 })
    expect(doc().lines[0].end_ms).toBe(5000)
  })

  it('drags a word start and discards a cancelled drag', () => {
    render(<Harness />)
    const start = slider('Начало слова 2 «два»')
    fireEvent.pointerDown(start, { clientX: 400, pointerId: 1, button: 0 })
    fireEvent.pointerMove(start, { clientX: 300, pointerId: 1 }) // 1500 ms, before the previous word ends
    fireEvent.pointerUp(start, { clientX: 300, pointerId: 1 })
    expect(spy).toHaveBeenLastCalledWith({ type: 'word/timing', lineId: L1, index: 1, startMs: 1800 })
    spy.mockClear()
    fireEvent.pointerDown(start, { clientX: 360, pointerId: 2, button: 0 })
    fireEvent.pointerMove(start, { clientX: 380, pointerId: 2 })
    fireEvent.pointerCancel(start, { pointerId: 2 })
    expect(spy).not.toHaveBeenCalled()
    expect(doc().lines[0].words[1].start_ms).toBe(1800)
  })

  it('drops an in-progress drag when the words shift, so it cannot land on another word', () => {
    render(<Harness />)
    const start = slider('Начало слова 2 «два»')
    fireEvent.pointerDown(start, { clientX: 400, pointerId: 3, button: 0 })
    fireEvent.pointerMove(start, { clientX: 420, pointerId: 3 })
    fireEvent.click(screen.getByRole('button', { name: 'test-delete-first-word' }))
    spy.mockClear()
    const shifted = slider('Начало слова 2 «три»')
    expect(shifted).not.toHaveClass('dragging')
    fireEvent.pointerUp(shifted, { clientX: 420, pointerId: 3 })
    expect(spy).not.toHaveBeenCalled()
    expect(slider('Начало слова 1 «два»')).toHaveAttribute('aria-valuenow', '2000')
  })

  it('names overview lines by the words they show, not an older stored text', () => {
    const initial = lyrics()
    initial.lines[0].text = 'Раз-два-три'
    render(<Harness initial={initial} />)
    const overview = screen.getByRole('group', { name: 'Обзор строк' })
    expect(within(overview).getByRole('button', { name: /Строка 1: Раз два три/ })).toBeInTheDocument()
  })

  it('moves handles from the keyboard by 10 ms, 100 ms with Shift, within bounds', () => {
    render(<Harness />)
    const end = slider('Конец слова 3 «три»')
    end.focus()
    fireEvent.keyDown(end, { key: 'ArrowRight' })
    expect(doc().lines[0].words[2].end_ms).toBe(3910)
    fireEvent.keyDown(end, { key: 'ArrowRight', shiftKey: true })
    expect(doc().lines[0].words[2].end_ms).toBe(4000)
    fireEvent.keyDown(end, { key: 'ArrowRight' }) // the line ends at 4000
    expect(doc().lines[0].words[2].end_ms).toBe(4000)
    fireEvent.keyDown(end, { key: 'ArrowLeft' })
    expect(doc().lines[0].words[2].end_ms).toBe(3990)
    const lineStart = slider('Начало строки')
    fireEvent.keyDown(lineStart, { key: 'Home' })
    expect(doc().lines[0].start_ms).toBe(0)
    fireEvent.keyDown(lineStart, { key: 'End' })
    expect(doc().lines[0].start_ms).toBe(1000)
  })
})

describe('LyricsTimeline media time', () => {
  it('highlights the active line and word from the shared media clock only', () => {
    render(<Harness />)
    const overview = screen.getByRole('group', { name: 'Обзор строк' })
    const first = within(overview).getByRole('button', { name: /Строка 1/ })
    expect(first).not.toHaveClass('active')
    act(() => clock.set(2100))
    expect(first).toHaveClass('active')
    expect(screen.getByTestId('timeline-word-1')).toHaveClass('active')
    expect(screen.getByTestId('timeline-word-0')).not.toHaveClass('active')
    expect(screen.getByTestId('timeline-playhead').style.left).toBe('42%')
    act(() => clock.set(4500))
    expect(first).not.toHaveClass('active')
    act(() => clock.set(null))
    expect(screen.queryByTestId('timeline-playhead')).toBeNull()
  })

  it('marks low-confidence words', () => {
    render(<Harness />)
    expect(screen.getByTestId('timeline-word-1')).toHaveClass('low-confidence')
    expect(screen.getByTestId('timeline-word-0')).not.toHaveClass('low-confidence')
  })
})
