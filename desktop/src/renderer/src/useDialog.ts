import { type RefObject, useEffect, useRef } from 'react'

const FOCUSABLE = 'a[href], button:not(:disabled), input:not(:disabled):not([type="hidden"]), select:not(:disabled), textarea:not(:disabled), [tabindex]:not([tabindex="-1"])'

const shown = (el: HTMLElement) => el.offsetParent !== null || el === document.activeElement

// useDialog holds the keyboard inside a dialog: Tab goes round what's in it, Esc closes
// it, and focus goes back where it was. Everything behind is under a scrim, so nothing
// there can be reached by a mouse either. The gallery draws dialogs in a frame, where none
// of this should happen.
export function useDialog(dialog: RefObject<HTMLElement | null>, onClose: () => void, preview?: boolean): void {
  const close = useRef(onClose)
  close.current = onClose
  // Read while drawing, because autofocus has moved it by the time an effect runs.
  const before = useRef(document.activeElement as HTMLElement | null)

  useEffect(() => {
    if (preview) return
    const back = before.current
    // Whatever asked for autofocus has it. Anything else starts on the dialog, without a
    // ring on a control nobody chose.
    if (!dialog.current?.contains(document.activeElement)) dialog.current?.focus()
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        close.current()
        return
      }
      if (e.key !== 'Tab' || !dialog.current) return
      const stops = [...dialog.current.querySelectorAll<HTMLElement>(FOCUSABLE)].filter(shown)
      const at = stops.indexOf(document.activeElement as HTMLElement)
      const next = stops[e.shiftKey ? (at <= 0 ? stops.length - 1 : at - 1) : (at + 1) % stops.length]
      e.preventDefault()
      ;(next ?? dialog.current).focus()
    }
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('keydown', onKey)
      if (back?.isConnected && back !== document.body) back.focus()
    }
  }, [dialog, preview])
}
