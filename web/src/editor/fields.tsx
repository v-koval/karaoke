import { useEffect, useId, useState, type KeyboardEvent } from 'react'

// Draft-and-commit inputs: typing edits a local draft; Enter or leaving the
// field commits it (one undo step), Escape reverts. An invalid draft is not
// committed and shows the Russian message returned by validate/onCommit.

interface BaseProps {
  label: string
  disabled?: boolean
  className?: string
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
      inputProps={{ type: 'number', min, max, step, inputMode: integer ? 'numeric' : 'decimal' }}
      value={String(value)}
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
      inputProps={{ type: 'text' }}
      value={value}
      commitEmpty={commitEmpty}
      onCommit={(raw) => onCommit(raw) ?? null}
    />
  )
}

function DraftField({
  label,
  value,
  disabled,
  className,
  inputProps,
  commitEmpty,
  onCommit,
}: BaseProps & {
  value: string
  inputProps: Record<string, string | number>
  commitEmpty?: boolean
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
      <label htmlFor={id}>{label}</label>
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
