import { useEffect } from 'react'
import { isTyping } from './DiffView'

type Keys = {
  palette: () => void
  newSession: () => void
  inspector: () => void
  sidebar: () => void
  shortcuts: () => void
  settings: () => void
  needs: (n: number) => void
}

// useAppKeys is the keys that work from anywhere (§4.10 of docs/design.md). Nothing
// here approves anything, deliberately: see §5.
export function useAppKeys(keys: Keys): void {
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.isComposing) return
      if (e.metaKey || e.ctrlKey) {
        if (e.shiftKey || e.altKey) return
        if (e.key === 'k') keys.palette()
        else if (e.key === 'n') keys.newSession()
        else if (e.key === '\\') keys.inspector()
        else if (e.key === 'b') keys.sidebar()
        else if (e.key === ',') keys.settings()
        else if (/^[1-9]$/.test(e.key)) keys.needs(Number(e.key))
        else return
        e.preventDefault()
      } else if (e.key === '?' && !isTyping(e.target)) {
        keys.shortcuts()
      }
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [keys])
}
