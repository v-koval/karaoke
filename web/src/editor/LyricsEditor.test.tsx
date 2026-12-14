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
  it('shows the line text read-only, built from the words', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    const text = screen.getByRole('textbox', { name: 'Текст строки 1' })
    expect(text).toHaveAttribute('readonly')
    expect(text).toHaveValue('Раз два три')
    expect(text).toHaveAccessibleDescription('Меняется через слова строки')
    await press(user, 'Слова строки 1')
    await typeInto(user, 'Слово 1', 'Рас')
    expect(screen.getByRole('textbox', { name: 'Текст строки 1' })).toHaveValue('Рас два три')
  })

  it('keeps the line text editable for a line without words', async () => {
    const initial = lyrics()
    initial.lines[1].words = []
    const user = userEvent.setup()
    render(<Harness initial={initial} />)
    await typeInto(user, 'Текст строки 2', 'ля-ля')
    expect(doc().lines[1].text).toBe('ля-ля')
  })

  it('edits line timing in numeric fields and keeps an invalid value visible with the reason', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    const end = await typeInto(user, 'Конец строки 1', '5200')
    expect(end).toHaveValue('5200')
    expect(end).toHaveAttribute('aria-invalid', 'true')
    expect(screen.getByRole('alert')).toHaveTextContent(/следующей/)
    expect(doc().lines[0].end_ms).toBe(4000)
    await typeInto(user, 'Конец строки 1', '4500')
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
    await typeInto(user, 'Начало слова 2', '1900')
    await typeInto(user, 'Конец слова 2', '2900')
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

  it('splits an older line whose stored text diverged, using the words it shows', async () => {
    const initial = lyrics()
    initial.lines[0].text = 'Раз-два-три'
    const user = userEvent.setup()
    render(<Harness initial={initial} />)
    await press(user, 'Слова строки 1')
    await press(user, 'Разделить строку перед словом 3')
    expect(doc().lines.map((l) => l.text)).toEqual(['Раз два', 'три', 'четыре пять'])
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
    await press(user, 'Слова строки 2')
    await typeInto(user, 'Слово 2', 'шесть')
    await press(user, 'Отменить правку текста')
    expect(doc().lines[1].text).toBe('четыре пять')
    await press(user, 'Повторить правку текста')
    expect(doc().lines[1].text).toBe('четыре шесть')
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

describe('LyricsEditor deleting and merging', () => {
  it('merges a word with the next one', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    await press(user, 'Слова строки 1')
    expect(screen.queryByRole('button', { name: 'Объединить слово 3 со следующим' })).toBeNull()
    await press(user, 'Объединить слово 2 со следующим')
    expect(doc().lines[0].words.map((w) => w.text)).toEqual(['Раз', 'дватри'])
    expect(screen.getByLabelText('Слово 2')).toHaveValue('дватри')
    expect(screen.queryByLabelText('Слово 3')).toBeNull()
  })

  it('deletes a word with its button and shows the shifted words', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    await press(user, 'Слова строки 1')
    await press(user, 'Удалить слово 1')
    expect(doc().lines[0].words.map((w) => w.text)).toEqual(['два', 'три'])
    expect(screen.getByLabelText('Слово 1')).toHaveValue('два')
    expect(screen.getByLabelText('Начало слова 1')).toHaveValue('0:02.000')
  })

  it('deletes a cleared word, leaves no empty field and offers undo', async () => {
    const initial = lyrics()
    initial.lines[0].words[1].text = 'да'
    initial.lines[0].words[2].text = 'да'
    initial.lines[0].text = 'Раз да да'
    const user = userEvent.setup()
    render(<Harness initial={initial} />)
    await press(user, 'Слова строки 1')
    await typeInto(user, 'Слово 2', '')
    expect(doc().lines[0].words.map((w) => w.text)).toEqual(['Раз', 'да'])
    expect(screen.getByLabelText('Слово 2')).toHaveValue('да')
    expect(screen.getByRole('status', { name: 'Сообщения редактора текста' })).toHaveTextContent('Слово удалено — можно отменить')
    await press(user, 'Отменить правку текста')
    expect(doc().lines[0].words.map((w) => w.text)).toEqual(['Раз', 'да', 'да'])
  })

  it('removes a line when its last word is deleted and says so', async () => {
    const initial = lyrics()
    initial.lines[1].words = initial.lines[1].words.slice(0, 1)
    initial.lines[1].text = 'четыре'
    const user = userEvent.setup()
    render(<Harness initial={initial} />)
    await press(user, 'Слова строки 2')
    await press(user, 'Удалить слово 1')
    expect(doc().lines.map((l) => l.id)).toEqual([L1])
    expect(screen.getByRole('status', { name: 'Сообщения редактора текста' })).toHaveTextContent('Строка удалена — в ней не осталось слов')
  })

  it('deletes a line', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    await press(user, 'Удалить строку 1')
    expect(doc().lines.map((l) => l.id)).toEqual([L2])
    expect(screen.getByLabelText('Текст строки 1')).toHaveValue('четыре пять')
    expect(screen.getByRole('status', { name: 'Сообщения редактора текста' })).toHaveTextContent('Строка удалена — можно отменить')
    expect(screen.getByRole('button', { name: 'Слова строки 1' })).toHaveFocus()
    await press(user, 'Удалить строку 1')
    expect(screen.getByText('В тексте нет строк.')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Отменить правку текста' })).toHaveFocus()
  })

  it('keeps keyboard focus on the nearest word after a delete or merge', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    await press(user, 'Слова строки 1')
    await press(user, 'Удалить слово 1')
    expect(screen.getByLabelText('Слово 1')).toHaveFocus()
    expect(screen.getByRole('status', { name: 'Сообщения редактора текста' })).toHaveTextContent('Слово удалено — можно отменить')
    await press(user, 'Объединить слово 1 со следующим')
    expect(screen.getByLabelText('Слово 1')).toHaveFocus()
    await typeInto(user, 'Слово 1', '')
    // The line lost its last word and was removed: focus moves to the line now in its place.
    expect(screen.getByRole('button', { name: 'Слова строки 1' })).toHaveFocus()
  })

  it('moves focus to the previous line when the last line loses its last word', async () => {
    const initial = lyrics()
    initial.lines[1].words = initial.lines[1].words.slice(0, 1)
    initial.lines[1].text = 'четыре'
    const user = userEvent.setup()
    render(<Harness initial={initial} />)
    await press(user, 'Слова строки 2')
    await press(user, 'Удалить слово 1')
    expect(screen.getByRole('button', { name: 'Слова строки 1' })).toHaveFocus()
  })

  it('keeps focus on the same word field after deleting a middle word by clearing it', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    await press(user, 'Слова строки 1')
    await typeInto(user, 'Слово 2', '')
    expect(screen.getByLabelText('Слово 2')).toHaveFocus()
    expect(screen.getByLabelText('Слово 2')).toHaveValue('три')
  })
})

describe('LyricsEditor adding a word', () => {
  it('adds an empty word after the current one, focuses it and fills it from the keyboard', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    await press(user, 'Слова строки 1')
    await press(user, 'Добавить слово после 1')
    const added = screen.getByLabelText('Слово 2')
    expect(added).toHaveFocus()
    expect(added).toHaveValue('')
    expect(screen.getByLabelText('Начало слова 2')).toHaveValue('0:01.400')
    await user.keyboard('и{Enter}')
    expect(doc().lines[0].words.map((w) => w.text)).toEqual(['Раз', 'и', 'два', 'три'])
    expect(doc().lines[0].words[0].end_ms).toBe(1400)
    expect(screen.getByRole('textbox', { name: 'Текст строки 1' })).toHaveValue('Раз и два три')
  })

  it('drops the added word when focus leaves it while still empty', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    await press(user, 'Слова строки 1')
    await press(user, 'Добавить слово после 3')
    expect(screen.getByLabelText('Слово 4')).toHaveFocus()
    await user.tab()
    expect(doc().lines[0].words.map((w) => w.text)).toEqual(['Раз', 'два', 'три'])
    expect(screen.queryByLabelText('Слово 4')).toBeNull()
    expect(screen.getByRole('status', { name: 'Сообщения редактора текста' })).toHaveTextContent('Слово удалено — можно отменить')
  })

  it('explains when a word is too short to share its time', async () => {
    const initial = lyrics()
    initial.lines[0].words[0] = { ...initial.lines[0].words[0], end_ms: 1001 }
    const user = userEvent.setup()
    render(<Harness initial={initial} />)
    await press(user, 'Слова строки 1')
    await press(user, 'Добавить слово после 1')
    expect(screen.getByRole('status', { name: 'Сообщения редактора текста' })).toHaveTextContent(/слишком короткое/)
    expect(doc().lines[0].words).toHaveLength(3)
  })
})

describe('LyricsEditor compact grid', () => {
  it('shows line and word times as m:ss.mmm and accepts m:ss input', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    expect(screen.getByLabelText('Конец строки 1')).toHaveValue('0:04.000')
    await typeInto(user, 'Конец строки 1', '0:04.5')
    expect(doc().lines[0].end_ms).toBe(4500)
    expect(screen.getByLabelText('Конец строки 1')).toHaveValue('0:04.500')
  })

  it('names icon buttons in full and leaves gaps for missing ones', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    const last = screen.getByRole('listitem', { name: `Строка ${doc().lines.length}` })
    expect(within(last).queryByRole('button', { name: /Объединить строку/ })).toBeNull()
    expect(last.querySelector('.row-actions .icon-gap')).not.toBeNull()
    const remove = screen.getByRole('button', { name: 'Удалить строку 1' })
    expect(remove).toHaveAttribute('title', 'Удалить строку 1')
    expect(remove).toHaveTextContent('×')
    await press(user, 'Слова строки 1')
    const words = screen.getByRole('group', { name: 'Слова строки 1' })
    const rows = words.querySelectorAll('[data-word-row]')
    expect(within(rows[0] as HTMLElement).queryByRole('button', { name: /Разделить/ })).toBeNull()
    expect(within(rows[rows.length - 1] as HTMLElement).queryByRole('button', { name: /Объединить слово/ })).toBeNull()
    expect(within(rows[1] as HTMLElement).getByRole('button', { name: 'Разделить строку перед словом 2' })).toBeInTheDocument()
  })

  it('shows the word count on the words toggle', () => {
    render(<Harness />)
    expect(screen.getByRole('button', { name: 'Слова строки 1' })).toHaveTextContent('▸ 3')
  })

  it('explains refusals in m:ss.mmm, matching the fields', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    await typeInto(user, 'Конец строки 1', '5200')
    expect(screen.getByRole('alert')).toHaveTextContent(/начинается в 0:0\d\.\d{3}\)/)
    expect(screen.getByRole('alert')).not.toHaveTextContent(/мс/)
  })

  it('refuses a time past the end of the song before editing', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    await typeInto(user, 'Начало строки 1', '0:11')
    expect(screen.getByRole('alert')).toHaveTextContent('Время должно быть не позже 0:10.000')
    expect(doc().lines[0].start_ms).not.toBe(11000)
  })

  it('announces the confidence and the word count to assistive technology', () => {
    render(<Harness />)
    const first = screen.getByRole('listitem', { name: 'Строка 1' })
    expect(within(first).getByText(/уверенность/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Слова строки 1' })).toHaveAccessibleDescription('Слов: 3')
  })
})

