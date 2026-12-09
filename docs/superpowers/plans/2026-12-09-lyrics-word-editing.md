# Lyrics Word Editing Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** In the lyrics editor, let users merge and delete words and delete lines. Clearing a word's text deletes the word. The whole-line text is shown read-only and derived from its words.

**Architecture:**
- All document changes stay in the pure reducer `web/src/editor/lyricsReducer.ts`. The new actions are `word/merge`, `word/delete` and `line/delete`. Every word action rebuilds `line.text` from the words, and removing a line's last word removes the line.
- `LyricsEditor.tsx` renders the read-only text and the new buttons.
- `EditorPage.tsx` drops a selection that points to a deleted line.
- Spec: `docs/superpowers/specs/2026-12-09-lyrics-word-editing-design.md`.

**Tech Stack:** React 19 + TypeScript, Vitest + Testing Library. Tests run only in Docker Node 22; host Node 24 is forbidden.

**Test command** (from the repo root `D:\Project\Karaoke`, Git Bash):

```
MSYS_NO_PATHCONV=1 docker run --rm -v "/d/Project/Karaoke/web:/src" -w /src node:22-bookworm-slim@sha256:be979e5523c76fa4d5ca4ebd3099078f220aa47ec39c48ad5b5df9314debd6eb sh -c "npm test -- --pool=vmThreads --maxWorkers=2 <FILES>"
```

`<FILES>` is a test path, e.g. `src/editor/lyricsReducer.test.ts`. For the full run with build, replace the command after `sh -c` with `"npm test -- --pool=vmThreads --maxWorkers=2 && npm run build"`.

---

### Task 1: Reducer actions and derived line text

**Files:**
- Modify: `web/src/editor/lyricsReducer.ts` (action union lines 19-31; `apply` lines 172-218)
- Test: `web/src/editor/lyricsReducer.test.ts`

- [ ] **Step 1: Write the failing tests**

Replace the test `leaves a hand-edited line text alone when a word changes` (currently lines 66-71) with:

```ts
  it('rebuilds a hand-edited line text from the words when a word changes', () => {
    let s = run({ type: 'line/text', lineId: L1, text: 'Раз — два — три' })
    s = run({ type: 'word/text', lineId: L1, index: 0, text: 'Рас' }, s)
    expect(s.present.lines[0].text).toBe('Рас два три')
    expect(s.present.lines[0].words[0].text).toBe('Рас')
  })
```

Add `LINE_DELETED_EMPTY` and `WORD_DELETED` to the import from `./lyricsReducer`. Then append this block at the end of the file:

```ts
describe('word and line deletion and merging', () => {
  it('merges a word with the next one without a space', () => {
    const res = applyLyricsAction(h0(), { type: 'word/merge', lineId: L1, index: 1 })
    expect(res.applied).toBe(true)
    const line = res.history.present.lines[0]
    expect(line.words).toEqual([
      { text: 'Раз', start_ms: 1000, end_ms: 1800, confidence: 0.9 },
      { text: 'дватри', start_ms: 2000, end_ms: 3900, confidence: 0.4 },
    ])
    expect(line.text).toBe('Раз дватри')
    expect(line.start_ms).toBe(1000)
    expect(line.end_ms).toBe(4000)
    expect(validateLyrics(res.history.present)).toEqual([])
  })

  it('refuses to merge the last word of a line', () => {
    const s = h0()
    const res = applyLyricsAction(s, { type: 'word/merge', lineId: L1, index: 2 })
    expect(res.history).toBe(s)
    expect(res.error).toMatch(/последнее слово/)
  })

  it('deletes a word, rebuilds the line text and keeps every timing', () => {
    const res = applyLyricsAction(h0(), { type: 'word/delete', lineId: L1, index: 0 })
    const line = res.history.present.lines[0]
    expect(line.words).toEqual(lyrics().lines[0].words.slice(1))
    expect(line.text).toBe('два три')
    expect([line.start_ms, line.end_ms]).toEqual([1000, 4000])
    expect(res.warnings).toEqual([])
  })

  it('deletes a word whose text is cleared and says it can be undone', () => {
    const res = applyLyricsAction(h0(), { type: 'word/text', lineId: L1, index: 1, text: '   ' })
    expect(res.applied).toBe(true)
    expect(res.warnings).toEqual([WORD_DELETED])
    expect(res.history.present.lines[0].words.map((w) => w.text)).toEqual(['Раз', 'три'])
    expect(res.history.present.lines[0].text).toBe('Раз три')
  })

  it('removes the line when its last word is deleted', () => {
    let res = applyLyricsAction(h0(), { type: 'word/delete', lineId: L2, index: 0 })
    res = applyLyricsAction(res.history, { type: 'word/text', lineId: L2, index: 0, text: '' })
    expect(res.history.present.lines.map((l) => l.id)).toEqual([L1])
    expect(res.warnings).toEqual([LINE_DELETED_EMPTY])
  })

  it('deletes lines, including the last remaining one', () => {
    let s = run({ type: 'line/delete', lineId: L1 })
    expect(s.present.lines.map((l) => l.id)).toEqual([L2])
    s = run({ type: 'line/delete', lineId: L2 }, s)
    expect(s.present.lines).toEqual([])
    expect(validateLyrics(s.present)).toEqual([])
  })

  it('refuses unknown lines and word positions', () => {
    const s = h0()
    expect(applyLyricsAction(s, { type: 'line/delete', lineId: NEW }).error).toBe('Строка не найдена')
    expect(applyLyricsAction(s, { type: 'word/delete', lineId: L1, index: 3 }).error).toBe('Слово не найдено')
    expect(applyLyricsAction(s, { type: 'word/delete', lineId: L1, index: 0.5 }).error).toBe('Слово не найдено')
    expect(applyLyricsAction(s, { type: 'word/merge', lineId: L1, index: -1 }).error).toBe('Слово не найдено')
  })

  it('undoes every new action back to the original document', () => {
    const actions: LyricsAction[] = [
      { type: 'word/merge', lineId: L1, index: 0 },
      { type: 'word/delete', lineId: L1, index: 2 },
      { type: 'word/text', lineId: L2, index: 1, text: '' },
      { type: 'line/delete', lineId: L2 },
    ]
    for (const action of actions) {
      const done = run(action)
      expect(done.past).toHaveLength(1)
      expect(run({ type: 'history/undo' }, done).present).toEqual(lyrics())
    }
  })
})
```

- [ ] **Step 2: Run the tests to verify they fail**

Run the test command with `<FILES>` = `src/editor/lyricsReducer.test.ts`.
Expected: FAIL. Type/import errors for `WORD_DELETED`, `LINE_DELETED_EMPTY` and the new action types, and the rebuilt-text test fails because the text stays `Раз — два — три`.

- [ ] **Step 3: Implement**

In `lyricsReducer.ts`, extend the action union after the `word/timing` member:

```ts
  /** Joins word `index` with the following word (no space between them). */
  | { type: 'word/merge'; lineId: string; index: number }
  /** Removes word `index`; removing the line's last word removes the line. */
  | { type: 'word/delete'; lineId: string; index: number }
  /** Removes the line. */
  | { type: 'line/delete'; lineId: string }
```

Below `export const LANGUAGES = ...`, add:

```ts
/** Notice for a word removed by clearing its text. */
export const WORD_DELETED = 'Слово удалено — можно отменить'
/** Notice for a line removed because its last word was removed. */
export const LINE_DELETED_EMPTY = 'Строка удалена — в ней не осталось слов'
```

After `replaceLine`, add:

```ts
function removeLine(lyrics: Lyrics, index: number): Lyrics {
  const lines = lyrics.lines.slice()
  lines.splice(index, 1)
  return { ...lyrics, lines }
}

/**
 * Stores new words for line li. The line text is always the word join; a line
 * left without words is removed. `notice` is reported when the line stays.
 */
function withWords(lyrics: Lyrics, li: number, words: Word[], notice?: string): Outcome {
  if (words.length === 0) return { lyrics: removeLine(lyrics, li), warnings: [LINE_DELETED_EMPTY] }
  const line = lyrics.lines[li]
  return { lyrics: replaceLine(lyrics, li, { ...line, words, text: joinWords(words) }), warnings: notice ? [notice] : [] }
}
```

In `apply`:

1. Replace the `word/text` case with:

```ts
    case 'word/text': {
      const word = line.words[action.index]
      if (!word || !isInt(action.index)) return { error: 'Слово не найдено' }
      if (hasNul(action.text)) return { error: 'Текст не может содержать символ NUL' }
      const words = line.words.slice()
      if (action.text.trim() === '') {
        words.splice(action.index, 1)
        return withWords(lyrics, li, words, WORD_DELETED)
      }
      words[action.index] = { ...word, text: action.text }
      return withWords(lyrics, li, words)
    }
```

2. Add these cases before `default`:

```ts
    case 'word/merge': {
      const a = line.words[action.index]
      if (!a || !isInt(action.index)) return { error: 'Слово не найдено' }
      const b = line.words[action.index + 1]
      if (!b) return { error: 'Это последнее слово строки — объединять не с чем' }
      const words = line.words.slice()
      words.splice(action.index, 2, { ...a, text: a.text + b.text, end_ms: b.end_ms, confidence: Math.min(a.confidence, b.confidence) })
      return withWords(lyrics, li, words)
    }
    case 'word/delete': {
      if (!line.words[action.index] || !isInt(action.index)) return { error: 'Слово не найдено' }
      const words = line.words.slice()
      words.splice(action.index, 1)
      return withWords(lyrics, li, words)
    }
    case 'line/delete':
      return { lyrics: removeLine(lyrics, li) }
```

3. Update the header comment of the file (lines 4-13). After "Words have no persistent IDs...", add: "A line's text is the join of its words: every word edit rebuilds it, and a line left without words is removed. `line/text` stays for lines that have no words."

- [ ] **Step 4: Run the tests to verify they pass**

Same command. Expected: PASS for the whole `lyricsReducer.test.ts`.

- [ ] **Step 5: Commit**

```bash
git add web/src/editor/lyricsReducer.ts web/src/editor/lyricsReducer.test.ts
git commit -m "feat(editor): merge and delete lyric words and lines"
```

The message must end with the trailer `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.

---

### Task 2: Editor UI: read-only line text and new buttons

**Files:**
- Modify: `web/src/editor/LyricsEditor.tsx` (`LineRow`, lines 101-195)
- Test: `web/src/editor/LyricsEditor.test.tsx`

- [ ] **Step 1: Write the failing tests**

In `LyricsEditor.test.tsx`:

1. Replace `edits a line text with the keyboard` (lines 85-90) with:

```ts
  it('shows the line text read-only, built from the words', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    const text = screen.getByLabelText('Текст строки 1')
    expect(text.tagName).not.toBe('INPUT')
    expect(text).toHaveTextContent('Раз два три')
    await press(user, 'Слова строки 1')
    await typeInto(user, 'Слово 1', 'Рас')
    expect(screen.getByLabelText('Текст строки 1')).toHaveTextContent('Рас два три')
  })

  it('keeps the line text editable for a line without words', async () => {
    const initial = lyrics()
    initial.lines[1].words = []
    const user = userEvent.setup()
    render(<Harness initial={initial} />)
    await typeInto(user, 'Текст строки 2', 'ля-ля')
    expect(doc().lines[1].text).toBe('ля-ля')
  })
```

2. In `undoes and redoes lyrics edits` (lines 151-160), replace the `typeInto(user, 'Текст строки 2', 'пять шесть')` edit with a word edit:

```ts
    await press(user, 'Слова строки 2')
    await typeInto(user, 'Слово 2', 'шесть')
    await press(user, 'Отменить правку текста')
    expect(doc().lines[1].text).toBe('четыре пять')
    await press(user, 'Повторить правку текста')
    expect(doc().lines[1].text).toBe('четыре шесть')
```

Keep the existing first assertion (undo disabled).

3. Append a new block at the end of the file:

```ts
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
    expect(screen.getByLabelText('Начало слова 1, мс')).toHaveValue(2000)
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
    expect(screen.getByLabelText('Текст строки 1')).toHaveTextContent('четыре пять')
    await press(user, 'Удалить строку 1')
    expect(screen.getByText('В тексте нет строк.')).toBeInTheDocument()
  })
})
```

- [ ] **Step 2: Run the tests to verify they fail**

Run the test command with `<FILES>` = `src/editor/LyricsEditor.test.tsx`.
Expected: FAIL. The line text is still an `INPUT`, the buttons «Объединить слово…», «Удалить слово…» and «Удалить строку…» do not exist, and the duplicate-word test can show a stale empty field.

- [ ] **Step 3: Implement**

In `LyricsEditor.tsx`, inside `LineRow`:

1. Replace the line-text `TextField` (line 136) with:

```tsx
        {line.words.length === 0 ? (
          <TextField className="line-text" label={`Текст строки ${number}`} value={line.text} onCommit={(text) => run({ type: 'line/text', lineId: line.id, text })} />
        ) : (
          <p className="line-text line-text-readonly" aria-label={`Текст строки ${number}`}>
            {line.words.map((w) => w.text).join(' ')}
          </p>
        )}
```

2. In the `actions` div (after the merge-lines button), add:

```tsx
        <button type="button" onClick={() => act({ type: 'line/delete', lineId: line.id })}>
          Удалить строку {number}
        </button>
```

3. In the word rows:
   - Change the row key from `key={k}` to `key={`${line.words.length}:${k}`}`. Every delete or merge changes the word count, so the fields remount with the new values; a stale draft cannot survive, even when neighbouring words have equal text.
   - After the split button block, add:

```tsx
              {k < line.words.length - 1 && (
                <button type="button" onClick={() => act({ type: 'word/merge', lineId: line.id, index: k })}>
                  Объединить слово {k + 1} со следующим
                </button>
              )}
              <button type="button" onClick={() => act({ type: 'word/delete', lineId: line.id, index: k })}>
                Удалить слово {k + 1}
              </button>
```

4. Update the component doc comment (lines 27-33): the line text is read-only and built from the words (editable only for lines without words); words can be merged and deleted; clearing a word deletes it.

5. In `web/src/editor/editor.css` (it holds the `.lyrics-line` rules), add:

```css
.line-text-readonly {
  margin: 0;
  padding: 0.35rem 0.5rem;
  border: 1px dashed var(--border);
  border-radius: 4px;
  min-width: 12rem;
}
```

- [ ] **Step 4: Run the tests to verify they pass**

Same command. Expected: PASS for the whole `LyricsEditor.test.tsx`.

- [ ] **Step 5: Commit**

```bash
git add web/src/editor/LyricsEditor.tsx web/src/editor/LyricsEditor.test.tsx web/src/editor/editor.css
git commit -m "feat(editor): read-only line text with word merge and delete buttons"
```

The message must end with the trailer `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.

---

### Task 3: Editor page: drop the selection of a deleted line; full verification

**Files:**
- Modify: `web/src/editor/EditorPage.tsx` (state at line 55; hooks must stay before the early return at line 119)
- Test: `web/src/editor/EditorPage.lyrics.test.tsx`

- [ ] **Step 1: Write the failing test and update tests that typed into the line text**

In `EditorPage.lyrics.test.tsx` (the fixture line has one word, `Привет`):

1. In `autosaves lyrics edits made on the page together with the score` (lines 85-93), replace `commit('Текст строки 1', 'Здравствуй')` with:

```ts
    fireEvent.click(screen.getByRole('button', { name: 'Слова строки 1' }))
    commit('Слово 1', 'Здравствуй')
```

Keep the existing assertion `expect(body(posts[0]).lyrics.lines[0].text).toBe('Здравствуй')`. It still holds, because the line text is the word join.

2. In `lists local lyrics validation errors and does not save them` (lines 102-111), make the same replacement of the `commit(...)` line. Replace the last assertion with:

```ts
    expect(screen.getByLabelText('Текст строки 1')).toHaveTextContent('Здравствуй')
```

3. Add a test inside `describe('EditorPage lyrics, settings and preview', ...)`:

```ts
  it('closes the words of a deleted line, also after undo', async () => {
    await open()
    fireEvent.click(screen.getByRole('button', { name: 'Слова строки 1' }))
    expect(screen.getByRole('group', { name: 'Слова строки 1' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Удалить строку 1' }))
    expect(screen.getByText('В тексте нет строк.')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Отменить правку текста' }))
    expect(screen.getByRole('button', { name: 'Слова строки 1' })).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByRole('group', { name: 'Слова строки 1' })).toBeNull()
  })
```

- [ ] **Step 2: Run the tests to verify the new one fails**

Run the test command with `<FILES>` = `src/editor/EditorPage.lyrics.test.tsx`.
Expected: the new test FAILS. After undo the restored line is still selected, so its words group is open (`aria-expanded` is `true`). The two updated tests PASS.

- [ ] **Step 3: Implement**

In `EditorPage.tsx`, directly before `const header = (` (that is, before the early return), add:

```tsx
  // A deleted line cannot stay selected (undo would otherwise reopen it).
  useEffect(() => {
    if (lyricLine && rev.lyrics && !rev.lyrics.lines.some((l) => l.id === lyricLine)) setLyricLine(null)
  }, [rev.lyrics, lyricLine])
```

`useEffect` is already imported.

- [ ] **Step 4: Run the full frontend suite and build**

Run the full test command (`npm test ... && npm run build`).
Expected: every test file passes; `tsc -b && vite build` exits 0.

- [ ] **Step 5: Commit**

```bash
git add web/src/editor/EditorPage.tsx web/src/editor/EditorPage.lyrics.test.tsx
git commit -m "fix(editor): drop the selection of a deleted lyric line"
```

The message must end with the trailer `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.

- [ ] **Step 6: Check the e2e specs for the old editable line text**

Run `grep -rn "Текст строки" web/e2e`. Expected: no matches; if any exist, update them to edit a word instead and run that spec.
