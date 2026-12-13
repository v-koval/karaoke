import { useId, useRef, useState, type KeyboardEvent, type ReactNode } from 'react'

export interface EditorTab {
  id: string
  label: string
  panel: ReactNode
}

/**
 * WAI-ARIA tabs for the editor sections. The first tab is selected on mount.
 * Inactive panels stay mounted (hidden) so their state, uploads and searches
 * survive switching.
 */
export function EditorTabs({ label, tabs }: { label: string; tabs: EditorTab[] }) {
  const base = useId()
  const [active, setActive] = useState(0)
  const refs = useRef<(HTMLButtonElement | null)[]>([])

  const select = (i: number) => {
    setActive(i)
    refs.current[i]?.focus()
  }

  const onKeyDown = (e: KeyboardEvent<HTMLButtonElement>, i: number) => {
    const last = tabs.length - 1
    const next =
      e.key === 'ArrowRight' ? (i === last ? 0 : i + 1)
      : e.key === 'ArrowLeft' ? (i === 0 ? last : i - 1)
      : e.key === 'Home' ? 0
      : e.key === 'End' ? last
      : null
    if (next === null) return
    e.preventDefault()
    select(next)
  }

  return (
    <div className="editor-tabs">
      <div role="tablist" aria-label={label} className="editor-tablist">
        {tabs.map((t, i) => (
          <button
            key={t.id}
            ref={(el) => {
              refs.current[i] = el
            }}
            type="button"
            role="tab"
            id={`${base}-tab-${t.id}`}
            aria-selected={i === active}
            aria-controls={`${base}-panel-${t.id}`}
            tabIndex={i === active ? 0 : -1}
            className="editor-tab"
            onClick={() => setActive(i)}
            onKeyDown={(e) => onKeyDown(e, i)}
          >
            {t.label}
          </button>
        ))}
      </div>
      {tabs.map((t, i) => (
        <div
          key={t.id}
          role="tabpanel"
          id={`${base}-panel-${t.id}`}
          aria-labelledby={`${base}-tab-${t.id}`}
          className="editor-tabpanel"
          hidden={i !== active}
        >
          {t.panel}
        </div>
      ))}
    </div>
  )
}
