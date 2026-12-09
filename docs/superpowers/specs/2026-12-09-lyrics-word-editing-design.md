# Lyrics editor: delete and merge words and lines, read-only line text

Date: 2026-12-09. Status: approved in conversation; awaiting spec review.

## Problem

- Speech recognition sometimes splits one word into two ("при" + "вет"). The
  editor has no way to merge or delete words.
- When a word's text is cleared, the empty word stays: empty fields remain.
- Lines can be merged and split, but not deleted.
- The whole-line text field is editable. Users edit it instead of the separate
  words, but the player shows the words (`KaraokePlayerCore.tsx` uses
  `line.text` only when a line has no words). Their edits are invisible on
  playback.

## Scope

Frontend editor only: `web/src/editor/lyricsReducer.ts`,
`web/src/editor/LyricsEditor.tsx`, the editor page's line selection, and their
tests. No server, schema (`contracts/lyrics.schema.json`) or worker changes:
every resulting document is already valid under the current schema.

## Behaviour

### Line text is derived from words

- For a line with words, the line text is shown as plain read-only text, not an
  input: always `words.map(w => w.text).join(' ')`.
- Every word action (text, merge, delete) sets `line.text` to that join. This
  replaces the current rule that syncs the line text only while it already
  equals the join. A line whose stored text diverged from its words (older
  edits) is normalized on its next word action.
- A line with no words keeps an editable text field (`line/text`), since its text
  is the only content and the player shows it.
- `line/split` builds each half's text from its own words, so older lines whose
  stored text diverged (and words containing a space) still split.
- `line/merge` sets the merged text to the word join when the result has words.
  It refuses to merge a line without words but with text into a line with words,
  because that text would become invisible and be lost.
- Merging two words with inconsistent timings (out of order, untimed) is refused
  with «Слова нельзя объединить: …».

### Word actions (new)

Buttons on every word row of an open line:

- **«Объединить слово N со следующим»** (not on the last word):
  `word/merge { lineId, index }`. The result is one word: text `a.text + b.text`
  with no separator, `start_ms = a.start_ms`, `end_ms = b.end_ms`,
  `confidence = min(a, b)`.
- **«Добавить слово после N»**: `word/insert { lineId, index }`.
  - Word N keeps the first half of its time, rounded down: `[start, mid)`.
  - A new empty word (confidence 1) gets the second half `[mid, end)`.
  - Keyboard focus moves to the new word's field.
  - Words that are untimed or shorter than 2 ms are refused with «Слово
    слишком короткое…».
  - An empty word field is committed when it is left, so a new word left empty
    is deleted like a cleared one.
- **«Удалить слово N»**: `word/delete { lineId, index }`. The word is removed and
  the timings of the other words and of the line are unchanged.
- Clearing a word's text (committing an empty or whitespace-only value) is the
  same as `word/delete`. The reducer returns the notice «Слово удалено — можно
  отменить».
- Deleting the line's last word deletes the whole line, with the notice «Строка
  удалена — в ней не осталось слов».

### Line action (new)

- **«Удалить строку N»**: `line/delete { lineId }`. It is available on every line.
  Deleting the last remaining line leaves an empty document, which the editor
  already shows as «В тексте нет строк.»
- If the deleted line was selected (its words were open), the selection is
  cleared.

### Undo, errors, accessibility

- All new actions go through the existing history: «Отменить правку текста»
  restores them.
- Unknown line or word → the existing errors «Строка не найдена» / «Слово не
  найдено».
- Buttons carry the line/word number in their text, as the existing ones do.
- The read-only line text is a `readonly` input labelled «Текст строки N», with
  the hint «Меняется через слова строки».
- Deleting a word or line reports «Слово удалено — можно отменить» / «Строка
  удалена — можно отменить».
- After a delete or merge, keyboard focus moves to the nearest word field. If
  that is gone, it moves to the "Слова строки N" toggle of the line now in that
  place, and if no lines remain, to the undo button.
- The timeline drops a drag in progress when the selected line's word count
  changes. Its overview names lines by their words.
- Word rows are keyed by position, so after a delete or merge the fields must
  show the new values. A field that kept a stale local draft would be a bug.

## Testing

- Reducer unit tests for each action:
  - merge (text, timings, confidence, last-word refusal);
  - delete;
  - empty-text delete with its notice;
  - delete of the last word removing the line;
  - line delete, including the last line;
  - derived `line.text` after each action, including normalization of a
    diverged text;
  - undo of each action.
- Component tests:
  - the read-only line text for lines with words;
  - the editable field for lines without words;
  - the new buttons and their accessible names;
  - fields after a delete/merge show the shifted words;
  - selection cleared after deleting the open line.
- Existing editor tests and the frontend build stay green (Node 22 Docker).
