import { act, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useRef, useState } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { LyricsEditor } from './LyricsEditor'
import { applyLyricsAction, createLyricsHistory, type LyricsAction, type LyricsResult } from './lyricsReducer'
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

function Harness({ initial = lyrics() }: { initial?: Lyrics }) {
  const ref = useRef(createLyricsHistory(initial))
  const [history, setHistory] = useState(ref.current)
  const [selected, setSelected] = useState<string | null>(null)
  const dispatch = (action: LyricsAction): LyricsResult => {
    const res = applyLyricsAction(ref.current, action)
    ref.current = res.history
    setHistory(res.history)
    return res
  }
  return (
    <MediaClockContext.Provider value={clock}>
      <LyricsEditor
        lyrics={history.present}
        canUndo={history.past.length > 0}
        canRedo={history.future.length > 0}
        dispatch={dispatch}
        selectedLineId={selected}
        onSelectLine={setSelected}
      />
      <output data-testid="doc">{JSON.stringify(history.present)}</output>
    </MediaClockContext.Provider>
  )
}

const doc = (): Lyrics => JSON.parse(screen.getByTestId('doc').textContent!)

/** Focuses a field the way Tab would and replaces its value from the keyboard. */
async function typeInto(user: ReturnType<typeof userEvent.setup>, label: string, value: string, submit = '{Enter}') {
  const input = screen.getByLabelText(label)
  act(() => input.focus())
  await user.keyboard('{Control>}a{/Control}{Backspace}')
  await user.keyboard(value + submit)
  return input
}

async function press(user: ReturnType<typeof userEvent.setup>, name: string | RegExp) {
  act(() => screen.getByRole('button', { name }).focus())
  await user.keyboard('{Enter}')
}

beforeEach(() => {
  clock = createMediaClock()
})

describe('LyricsEditor keyboard-only editing', () => {
  it('edits a line text with the keyboard', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    await typeInto(user, 'Текст строки 1', 'Раз, два, три!')
    expect(doc().lines[0].text).toBe('Раз, два, три!')
  })

  it('edits line timing in numeric fields and keeps an invalid value visible with the reason', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    const end = await typeInto(user, 'Конец строки 1, мс', '5200')
    expect(end).toHaveValue(5200)
    expect(end).toHaveAttribute('aria-invalid', 'true')
    expect(screen.getByRole('alert')).toHaveTextContent(/следующей/)
    expect(doc().lines[0].end_ms).toBe(4000)
    await typeInto(user, 'Конец строки 1, мс', '4500')
    expect(doc().lines[0].end_ms).toBe(4500)
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('opens the words of a line and edits word text and timing by position', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    await press(user, 'Слова строки 1')
    const words = screen.getByRole('group', { name: 'Слова строки 1' })
    expect(within(words).getAllByLabelText(/^Слово \d+$/)).toHaveLength(3)
    await typeInto(user, 'Слово 2', 'ДВА')
    expect(doc().lines[0].words[1].text).toBe('ДВА')
    expect(doc().lines[0].text).toBe('Раз ДВА три')
    await typeInto(user, 'Начало слова 2, мс', '1900')
    await typeInto(user, 'Конец слова 2, мс', '2900')
    expect(doc().lines[0].words[1]).toMatchObject({ start_ms: 1900, end_ms: 2900, confidence: 0.4 })
  })

  it('splits before a word with a new lowercase line id and merges back', async () => {
    vi.spyOn(crypto, 'randomUUID').mockReturnValue('AAAAAAAA-BBBB-4CCC-8DDD-EEEEEEEEEEE1' as ReturnType<Crypto['randomUUID']>)
    const user = userEvent.setup()
    render(<Harness />)
    await press(user, 'Слова строки 1')
    await press(user, 'Разделить строку перед словом 3')
    expect(doc().lines.map((l) => l.text)).toEqual(['Раз два', 'три', 'четыре пять'])
    expect(doc().lines[1].id).toBe('aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee1')
    await press(user, 'Объединить строку 1 со следующей')
    expect(doc().lines.map((l) => l.text)).toEqual(['Раз два три', 'четыре пять'])
    expect(doc().lines[0].words).toEqual(lyrics().lines[0].words)
  })

  it('explains instead of silently dropping edited line text on split', async () => {
    const initial = lyrics()
    initial.lines[0].text = 'Раз-два-три'
    const user = userEvent.setup()
    render(<Harness initial={initial} />)
    await press(user, 'Слова строки 1')
    await press(user, 'Разделить строку перед словом 3')
    expect(screen.getByRole('status', { name: 'Сообщения редактора текста' })).toHaveTextContent(/Текст строки не совпадает с её словами/)
    expect(doc().lines.map((l) => l.text)).toEqual(['Раз-два-три', 'четыре пять'])
  })

  it('shows the warning when untimed words stay on the left line', async () => {
    const initial = lyrics()
    initial.lines[0].words[1] = { text: 'два', start_ms: 2000, end_ms: 2000, confidence: 0.5 }
    const user = userEvent.setup()
    render(<Harness initial={initial} />)
    await press(user, 'Слова строки 1')
    await press(user, 'Разделить строку перед словом 3')
    expect(screen.getByRole('status', { name: 'Сообщения редактора текста' })).toHaveTextContent(/без корректного времени/)
  })

  it('undoes and redoes lyrics edits', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    expect(screen.getByRole('button', { name: 'Отменить правку текста' })).toBeDisabled()
    await typeInto(user, 'Текст строки 2', 'пять шесть')
    await press(user, 'Отменить правку текста')
    expect(doc().lines[1].text).toBe('четыре пять')
    await press(user, 'Повторить правку текста')
    expect(doc().lines[1].text).toBe('пять шесть')
  })

  it('changes the lyrics language', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    act(() => screen.getByLabelText('Язык текста').focus())
    await user.selectOptions(screen.getByLabelText('Язык текста'), 'en')
    expect(doc().language).toBe('en')
  })
})

describe('LyricsEditor highlighting', () => {
  it('marks lines and words with confidence below 0.5', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    const second = screen.getByRole('listitem', { name: /Строка 2/ })
    expect(second).toHaveClass('low-confidence')
    expect(within(second).getByText('низкая уверенность')).toBeInTheDocument()
    expect(screen.getByRole('listitem', { name: /Строка 1/ })).not.toHaveClass('low-confidence')
    await press(user, 'Слова строки 1')
    expect(screen.getByLabelText('Слово 2').closest('.word-row')).toHaveClass('low-confidence')
  })

  it('highlights the line playing at the shared media time', () => {
    render(<Harness />)
    const second = screen.getByRole('listitem', { name: /Строка 2/ })
    act(() => clock.set(6100))
    expect(second).toHaveClass('active')
    expect(second).toHaveAttribute('aria-current', 'true')
    act(() => clock.set(4500))
    expect(second).not.toHaveClass('active')
  })
})
