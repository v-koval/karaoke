import { useEffect, useId, useState, type KeyboardEvent } from 'react'
import { formatTime, parseTime } from './timeFormat'

// Draft-and-commit inputs: typing edits a local draft; Enter or leaving the
// field commits it (one undo step), Escape reverts. An invalid draft is not
// committed and shows the Russian message returned by validate/onCommit.

interface BaseProps {
  label: string
  disabled?: boolean
  className?: string
  /** Keeps the label for assistive technology but hides it visually (e.g. inside a table cell). */
  hideLabel?: boolean
}

export function integerError(value: number, min: number, max: number): string | null {
  return Number.isInteger(value) && value >= min && value <= max ? null : `Введите целое число от ${min} до ${max}`
}

export function NumberField({
  label,
  value,
  min,
  max,
  step = 1,
  integer = true,
  disabled,
  className,
  hideLabel,
  onCommit,
}: BaseProps & {
  value: number
  min: number
  max: number
  step?: number
  integer?: boolean
  /** Returns an error message to refuse the value. */
  onCommit(value: number): string | null | void
}) {
  return (
    <DraftField
      label={label}
      disabled={disabled}
      className={className}
      hideLabel={hideLabel}
      inputProps={{ type: 'number', min, max, step, inputMode: integer ? 'numeric' : 'decimal' }}
      value={String(value)}
      normalize={(raw) => (raw.trim() === '' || Number.isNaN(Number(raw)) ? raw : String(Number(raw)))}
      onCommit={(raw) => {
        const n = raw.trim() === '' ? Number.NaN : Number(raw)
        if (integer) {
          const err = integerError(n, min, max)
          if (err) return err
        } else if (!(n >= min && n <= max)) {
          return `Введите число от ${min} до ${max}`
        }
        return onCommit(n) ?? null
      }}
    />
  )
}

export function TextField({
  label,
  value,
  disabled,
  className,
  hideLabel,
  commitEmpty,
  onCommit,
}: BaseProps & {
  value: string
  /** Also commit an unchanged empty value (so an empty field can be cleaned up when left). */
  commitEmpty?: boolean
  onCommit(value: string): string | null | void
}) {
  return (
    <DraftField
      label={label}
      disabled={disabled}
      className={className}
      hideLabel={hideLabel}
      inputProps={{ type: 'text' }}
      value={value}
      commitEmpty={commitEmpty}
      onCommit={(raw) => onCommit(raw) ?? null}
    />
  )
}

export const TIME_FORMAT_ERROR = 'Введите время как м:сс.ммм или в миллисекундах'

/** Time in milliseconds shown and typed as m:ss.mmm; plain integer milliseconds are accepted too. */
export function TimeField({
  label,
  value,
  disabled,
  className,
  hideLabel,
  onCommit,
}: BaseProps & {
  value: number
  /** Returns an error message to refuse the value. */
  onCommit(ms: number): string | null | void
}) {
  return (
    <DraftField
      label={label}
      disabled={disabled}
      className={className}
      hideLabel={hideLabel}
      inputProps={{ type: 'text', inputMode: 'decimal', spellCheck: 'false', autoComplete: 'off' }}
      value={formatTime(value)}
      normalize={(raw) => {
        const ms = parseTime(raw)
        return ms === null ? raw : formatTime(ms)
      }}
      onCommit={(raw) => {
        const ms = parseTime(raw)
        if (ms === null) return TIME_FORMAT_ERROR
        return onCommit(ms) ?? null
      }}
    />
  )
}

function DraftField({
  label,
  value,
  disabled,
  className,
  hideLabel,
  inputProps,
  commitEmpty,
  normalize,
  onCommit,
}: BaseProps & {
  value: string
  inputProps: Record<string, string | number>
  commitEmpty?: boolean
  /** Canonical text for a draft; a draft that normalizes to the current value is not committed. */
  normalize?(raw: string): string
  onCommit(raw: string): string | null
}) {
  const id = useId()
  const [draft, setDraft] = useState(value)
  const [error, setError] = useState<string | null>(null)

  // Follow external changes (undo, another field) when not mid-edit.
  useEffect(() => {
    setDraft(value)
    setError(null)
  }, [value])

  const commit = () => {
    if (draft === value && !(commitEmpty && value === '')) {
      setError(null)
      return
    }
    if (normalize && normalize(draft) === value) {
      // The same value typed differently (e.g. 73800 for 1:13.800): show it canonically, no edit.
      setDraft(value)
      setError(null)
      return
    }
    const err = onCommit(draft)
    setError(err)
  }

  const onKeyDown = (ev: KeyboardEvent<HTMLInputElement>) => {
    if (ev.key === 'Enter') {
      ev.preventDefault()
      commit()
    } else if (ev.key === 'Escape') {
      setDraft(value)
      setError(null)
    }
  }

  return (
    <div className={`field ${className ?? ''}`}>
      <label htmlFor={id} className={hideLabel ? 'visually-hidden' : undefined}>
        {label}
      </label>
      <input
        id={id}
        {...inputProps}
        value={draft}
        disabled={disabled}
        aria-invalid={error ? true : undefined}
        aria-describedby={error ? `${id}-error` : undefined}
        onChange={(e) => setDraft(e.target.value)}
        onBlur={commit}
        onKeyDown={onKeyDown}
      />
      {error && (
        <span id={`${id}-error`} className="field-error" role="alert">
          {error}
        </span>
      )}
    </div>
  )
}
