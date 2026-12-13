import { useEffect, useRef, useState, type ReactNode } from 'react'

export type MenuEntry =
  | { type: 'heading'; label: string }
  | { type: 'separator' }
  | { type: 'item'; label: string; hint?: string; checked?: boolean; onSelect: () => void }

type Props = { label: string; trigger: ReactNode; entries: MenuEntry[]; title?: string }

// Menu is a small dropdown: click or Enter opens it, arrows move, Esc closes and gives
// focus back to the button.
export function Menu({ label, trigger, entries, title }: Props) {
  const [open, setOpen] = useState(false)
  const box = useRef<HTMLDivElement>(null)
  const button = useRef<HTMLButtonElement>(null)
  const list = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (!open) return
    list.current?.querySelector<HTMLElement>('[role^="menuitem"]')?.focus()
    const onDown = (e: MouseEvent) => {
      if (!box.current?.contains(e.target as Node)) setOpen(false)
    }
    document.addEventListener('mousedown', onDown)
    return () => document.removeEventListener('mousedown', onDown)
  }, [open])

  const close = () => {
    setOpen(false)
    button.current?.focus()
  }
  const onKey = (e: React.KeyboardEvent) => {
    const items = [...(list.current?.querySelectorAll<HTMLElement>('[role^="menuitem"]') ?? [])]
    const at = items.indexOf(document.activeElement as HTMLElement)
    if (e.key === 'Escape') close()
    else if (e.key === 'ArrowDown') items[(at + 1) % items.length]?.focus()
    else if (e.key === 'ArrowUp') items[(at - 1 + items.length) % items.length]?.focus()
    else return
    e.preventDefault()
    e.stopPropagation()
  }

  return (
    <div ref={box} className="menu-box">
      <button ref={button} className="menu-trigger" aria-haspopup="menu" aria-expanded={open} aria-label={label} title={title} onClick={() => setOpen(!open)}>
        {trigger}
      </button>
      {open && (
        <div ref={list} className="menu" role="menu" aria-label={label} onKeyDown={onKey}>
          {entries.map((entry, i) => {
            if (entry.type === 'heading') return <div key={i} className="menu-heading">{entry.label}</div>
            if (entry.type === 'separator') return <div key={i} className="menu-line" role="separator" />
            return (
              <button
                key={i}
                className="menu-item"
                role={entry.checked === undefined ? 'menuitem' : 'menuitemradio'}
                aria-checked={entry.checked}
                onClick={() => {
                  close()
                  entry.onSelect()
                }}
              >
                <span>{entry.label}</span>
                {entry.checked && <span className="menu-check">✓</span>}
                {entry.hint && <span className="menu-hint">{entry.hint}</span>}
              </button>
            )
          })}
        </div>
      )}
    </div>
  )
}
