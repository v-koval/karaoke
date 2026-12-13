import { fireEvent, render, screen, within } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { TempoEditor } from './TempoEditor'
import { makeScore } from './testFixtures'

function setup() {
  const score = makeScore()
  score.duration_ms = 200_000
  score.tempos = [
    { time_ms: 0, bpm: 120 },
    { time_ms: 73_800, bpm: 127.717 },
  ]
  const dispatch = vi.fn()
  render(<TempoEditor score={score} dispatch={dispatch} />)
  return dispatch
}

const commit = (label: string, value: string) => {
  const input = screen.getByLabelText(label)
  fireEvent.change(input, { target: { value } })
  fireEvent.keyDown(input, { key: 'Enter' })
}

describe('TempoEditor table', () => {
  it('lists tempos as table rows with m:ss.mmm times', () => {
    setup()
    const table = screen.getByRole('table', { name: 'Темп' })
    expect(within(table).getAllByRole('columnheader').map((h) => h.textContent)).toEqual(['№', 'Начало', 'BPM', 'Действия'])
    expect(screen.getByLabelText('Время темпа 2')).toHaveValue('1:13.800')
    expect(screen.getByLabelText('BPM темпа 2')).toHaveValue(127.717)
  })

  it('locks the first tempo', () => {
    setup()
    expect(screen.getByLabelText('Время темпа 1')).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Удалить темп 1' })).toBeDisabled()
  })

  it('edits a time typed as m:ss or milliseconds', () => {
    const dispatch = setup()
    commit('Время темпа 2', '1:20.5')
    expect(dispatch).toHaveBeenLastCalledWith({ type: 'tempo/updated', index: 1, timeMs: 80_500 })
    commit('Время темпа 2', '90000')
    expect(dispatch).toHaveBeenLastCalledWith({ type: 'tempo/updated', index: 1, timeMs: 90_000 })
  })

  it('refuses a malformed time', () => {
    const dispatch = setup()
    commit('Время темпа 2', '1:99')
    expect(dispatch).not.toHaveBeenCalled()
    expect(screen.getByRole('alert')).toHaveTextContent('м:сс.ммм')
  })

  it('removes and adds tempos', () => {
    const dispatch = setup()
    fireEvent.click(screen.getByRole('button', { name: 'Удалить темп 2' }))
    expect(dispatch).toHaveBeenLastCalledWith({ type: 'tempo/removed', index: 1 })
    fireEvent.change(screen.getByLabelText('Время нового темпа'), { target: { value: '2:00' } })
    fireEvent.change(screen.getByLabelText('BPM нового темпа'), { target: { value: '90' } })
    fireEvent.click(screen.getByRole('button', { name: 'Добавить темп' }))
    expect(dispatch).toHaveBeenLastCalledWith({ type: 'tempo/added', timeMs: 120_000, bpm: 90 })
  })

  it('ignores the same time typed in another format', () => {
    const dispatch = setup()
    commit('Время темпа 2', '73800')
    expect(dispatch).not.toHaveBeenCalled()
    expect(screen.getByLabelText('Время темпа 2')).toHaveValue('1:13.800')
  })

  it('clears the add form after adding', () => {
    setup()
    fireEvent.change(screen.getByLabelText('Время нового темпа'), { target: { value: '2:00' } })
    fireEvent.change(screen.getByLabelText('BPM нового темпа'), { target: { value: '90' } })
    fireEvent.click(screen.getByRole('button', { name: 'Добавить темп' }))
    expect(screen.getByLabelText('Время нового темпа')).toHaveValue('')
    expect(screen.getByLabelText('BPM нового темпа')).toHaveValue(null)
  })
})
