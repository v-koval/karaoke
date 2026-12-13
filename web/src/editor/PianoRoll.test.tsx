import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { PianoRoll, type PianoRollProps } from './PianoRoll'
import { BASS, D1, DRUMS, makeScore, N1, N2, NEW1 } from './testFixtures'
import { stubCanvas } from './testCanvas'

const viewport = { pxPerMs: 0.1, rowHeight: 10, scrollX: 0, scrollY: 0 }
// N1: pitch 48, 0–500 ms → x 0–50, y 790–800. N2: pitch 50, 1000–1250 ms → x 100–125, y 770–780.

function setup(over: Partial<PianoRollProps> = {}) {
  const dispatch = vi.fn()
  const onSelect = vi.fn()
  const props: PianoRollProps = {
    score: makeScore(), activeTrackId: BASS, selection: [], onSelect, dispatch, soloed: new Set(), initialViewport: viewport, ...over,
  }
  render(<PianoRoll {...props} />)
  const canvas = screen.getByRole('application', { name: /Пианоролл/ })
  return { dispatch, onSelect, canvas }
}

const at = (x: number, y: number, extra: Record<string, unknown> = {}) => ({ clientX: x, clientY: y, pointerId: 1, button: 0, ...extra })

beforeEach(() => {
  stubCanvas()
})

describe('PianoRoll pointer editing', () => {
  it('drags a note to a new pitch and time as one edit', () => {
    const { dispatch, onSelect, canvas } = setup()
    fireEvent.pointerDown(canvas, at(10, 795))
    expect(onSelect).toHaveBeenCalledWith([{ trackId: BASS, noteId: N1 }])
    fireEvent.pointerMove(canvas, at(35, 805))
    fireEvent.pointerMove(canvas, at(60, 815))
    expect(dispatch).not.toHaveBeenCalled()
    fireEvent.pointerUp(canvas, at(60, 815))
    expect(dispatch).toHaveBeenCalledTimes(1)
    expect(dispatch).toHaveBeenCalledWith({ type: 'note/moved', trackId: BASS, noteId: N1, pitch: 46, startMs: 500 })
  })

  it('resizes a note from its right edge', () => {
    const { dispatch, canvas } = setup()
    fireEvent.pointerDown(canvas, at(48, 795))
    fireEvent.pointerMove(canvas, at(98, 795))
    fireEvent.pointerUp(canvas, at(98, 795))
    expect(dispatch).toHaveBeenCalledWith({ type: 'note/resized', trackId: BASS, noteId: N1, durationMs: 1000 })
  })

  it('does not dispatch a click without movement', () => {
    const { dispatch, canvas } = setup()
    fireEvent.pointerDown(canvas, at(10, 795))
    fireEvent.pointerUp(canvas, at(10, 795))
    expect(dispatch).not.toHaveBeenCalled()
  })

  it('adds to the selection with Shift', () => {
    const { onSelect, canvas } = setup({ selection: [{ trackId: BASS, noteId: N1 }] })
    fireEvent.pointerDown(canvas, at(110, 775, { shiftKey: true }))
    expect(onSelect).toHaveBeenCalledWith([{ trackId: BASS, noteId: N1 }, { trackId: BASS, noteId: N2 }])
  })

  it('clears the selection on empty space', () => {
    const { onSelect, canvas } = setup({ selection: [{ trackId: BASS, noteId: N1 }] })
    fireEvent.pointerDown(canvas, at(300, 100))
    expect(onSelect).toHaveBeenCalledWith([])
  })

  it('ignores notes of other tracks', () => {
    const { onSelect, dispatch, canvas } = setup({ activeTrackId: DRUMS })
    fireEvent.pointerDown(canvas, at(10, 795))
    fireEvent.pointerUp(canvas, at(60, 815))
    expect(onSelect).toHaveBeenCalledWith([])
    expect(dispatch).not.toHaveBeenCalled()
  })

  it('adds a beat-long note on double click', () => {
    vi.spyOn(crypto, 'randomUUID').mockReturnValue(NEW1 as `${string}-${string}-${string}-${string}-${string}`)
    const { dispatch, onSelect, canvas } = setup()
    fireEvent.doubleClick(canvas, { clientX: 200, clientY: 615 })
    expect(dispatch).toHaveBeenCalledWith({
      type: 'note/added', trackId: BASS, note: { id: NEW1, pitch: 66, start_ms: 2000, duration_ms: 500, velocity: 100 },
    })
    expect(onSelect).toHaveBeenCalledWith([{ trackId: BASS, noteId: NEW1 }])
  })
})

describe('PianoRoll initial view', () => {
  it('starts scrolled to the active track notes', () => {
    const { onSelect, canvas } = setup({ initialViewport: undefined })
    // Rows are 12 px; pitches 48–50 are centred in the 520 px canvas.
    fireEvent.pointerDown(canvas, at(10, 278))
    expect(onSelect).toHaveBeenCalledWith([{ trackId: BASS, noteId: N1 }])
  })
})

describe('PianoRoll keyboard', () => {
  it('deletes the selection', () => {
    const selection = [{ trackId: BASS, noteId: N1 }, { trackId: BASS, noteId: N2 }]
    const { dispatch, onSelect, canvas } = setup({ selection })
    fireEvent.keyDown(canvas, { key: 'Delete' })
    expect(dispatch).toHaveBeenCalledWith({ type: 'notes/deleted', notes: selection })
    expect(onSelect).toHaveBeenCalledWith([])
  })

  it('moves the selected note by keys', () => {
    const { dispatch, canvas } = setup({ selection: [{ trackId: BASS, noteId: N2 }] })
    fireEvent.keyDown(canvas, { key: 'ArrowUp' })
    expect(dispatch).toHaveBeenLastCalledWith({ type: 'note/moved', trackId: BASS, noteId: N2, pitch: 51, startMs: 1000 })
    fireEvent.keyDown(canvas, { key: 'ArrowDown', shiftKey: true })
    expect(dispatch).toHaveBeenLastCalledWith({ type: 'note/moved', trackId: BASS, noteId: N2, pitch: 38, startMs: 1000 })
    fireEvent.keyDown(canvas, { key: 'ArrowRight' })
    expect(dispatch).toHaveBeenLastCalledWith({ type: 'note/moved', trackId: BASS, noteId: N2, pitch: 50, startMs: 1010 })
    fireEvent.keyDown(canvas, { key: 'ArrowLeft', shiftKey: true })
    expect(dispatch).toHaveBeenLastCalledWith({ type: 'note/resized', trackId: BASS, noteId: N2, durationMs: 240 })
  })

  it('selects the next and previous note of the active track', () => {
    const { onSelect, canvas } = setup({ selection: [{ trackId: BASS, noteId: N1 }] })
    fireEvent.keyDown(canvas, { key: ']' })
    expect(onSelect).toHaveBeenLastCalledWith([{ trackId: BASS, noteId: N2 }])
    fireEvent.keyDown(canvas, { key: '[' })
    expect(onSelect).toHaveBeenLastCalledWith([{ trackId: BASS, noteId: N1 }])
  })

  it('selects the first note when nothing is selected', () => {
    const { onSelect, canvas } = setup({ activeTrackId: DRUMS })
    fireEvent.keyDown(canvas, { key: ']' })
    expect(onSelect).toHaveBeenLastCalledWith([{ trackId: DRUMS, noteId: D1 }])
  })

  it('zooms with buttons and labels the canvas', () => {
    setup()
    expect(screen.getByRole('button', { name: 'Увеличить масштаб' })).toBeEnabled()
    fireEvent.click(screen.getByRole('button', { name: 'Уменьшить масштаб' }))
    expect(screen.getByRole('group', { name: 'Масштаб' })).toHaveTextContent('80%')
  })
})

describe('PianoRoll frame', () => {
  it('draws a keyboard and a bar ruler beside the roll, hidden from assistive technology', () => {
    setup()
    expect(screen.getByTestId('roll-keys')).toHaveAttribute('aria-hidden', 'true')
    expect(screen.getByTestId('roll-ruler')).toHaveAttribute('aria-hidden', 'true')
  })

  it('shows editing tools at the start of the toolbar', () => {
    setup({ tools: <button type="button">Отменить</button> })
    const buttons = screen.getAllByRole('button')
    expect(buttons[0]).toHaveTextContent('Отменить')
  })

  it('scrolls the roll with the wheel over the keyboard', () => {
    setup()
    const before = (screen.getByLabelText('Прокрутка по высоте') as HTMLInputElement).value
    fireEvent.wheel(screen.getByTestId('roll-keys'), { deltaY: 120 })
    expect((screen.getByLabelText('Прокрутка по высоте') as HTMLInputElement).value).not.toBe(before)
  })

  it('keeps the keyboard help collapsed but describing the canvas', () => {
    const { canvas } = setup()
    const help = screen.getByText('Подсказки по управлению').closest('details')!
    expect(help).not.toHaveAttribute('open')
    expect(canvas).toHaveAccessibleDescription(/Двойной щелчок — новая нота/)
  })
})
