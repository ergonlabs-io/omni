import { useCallback, useEffect, useState } from 'react'
import { setLook, startLook, useLook, useScheme } from './look/look'
import type { ThemeChoice } from './look/themes'

// View state: what a person arranged, kept on this machine and nowhere else. Storage can
// fail or be empty, and the app has to work the same either way.
export function load<T>(key: string, fallback: T): T {
  try {
    const raw = localStorage.getItem(key)
    return raw === null ? fallback : (JSON.parse(raw) as T)
  } catch {
    return fallback
  }
}

export function save(key: string, value: unknown): void {
  try {
    if (value === undefined) localStorage.removeItem(key)
    else localStorage.setItem(key, JSON.stringify(value))
  } catch {
    // It only means this isn't remembered.
  }
}

export function useStored<T>(key: string, fallback: T): [T, (next: T) => void] {
  const [value, setValue] = useState(() => load(key, fallback))
  const set = useCallback(
    (next: T) => {
      save(key, next)
      setValue(next)
    },
    [key],
  )
  return [value, set]
}

export function useMedia(query: string): boolean {
  const [on, setOn] = useState(() => window.matchMedia(query).matches)
  useEffect(() => {
    const media = window.matchMedia(query)
    const onChange = () => setOn(media.matches)
    onChange()
    media.addEventListener('change', onChange)
    return () => media.removeEventListener('change', onChange)
  }, [query])
  return on
}

// The transcript view a session opens with. A session can still change its own.
export const DEFAULT_VIEW = 'omni.transcriptView'

// Theme, skin and motion live in look/look.ts. These keep the names the rest of the app uses.
export type Theme = 'dark' | 'light'
export type { ThemeChoice }

// startTheme runs before the first render, after boot.js has already set the attributes
// before the first paint, so a light Mac never flashes dark.
export const startTheme = (forced?: string | null): void => startLook(forced)

// useTheme follows the OS until someone picks one (§8 of docs/design.md). The button in the
// sidebar flips between light and dark, and choosing a theme drops any skin, which
// brings a theme of its own.
export function useTheme(_forced?: Theme): { theme: Theme; choice: ThemeChoice; choose: (next: ThemeChoice) => void; toggle: () => void } {
  const look = useLook()
  const theme = useScheme()
  return {
    theme,
    choice: look.theme,
    choose: (next) => setLook({ theme: next, skin: undefined, skinBase: undefined }),
    toggle: () => setLook({ theme: theme === 'dark' ? 'light' : 'dark', skin: undefined, skinBase: undefined }),
  }
}

export type Panes = {
  sidebar: boolean
  sidebarOver: boolean // floating over the session, in a window too narrow for it
  rail: boolean
  railOver: boolean
  toggleSidebar: () => void
  toggleRail: () => void
  // The browser pane takes the rail's place while it's open, at a width of its own.
  browser: boolean
  browserOver: boolean // floating, in a window too narrow for it beside the session
  toggleBrowser: () => void
  showBrowser: (on: boolean) => void
  browserWidth: number
  setBrowserWidth: (w: number) => void
  // The document pane takes the same place. One of the two shows at a time.
  document: boolean
  documentOver: boolean
  toggleDocument: () => void
  showDocument: (on: boolean) => void
  documentWidth: number
  setDocumentWidth: (w: number) => void
}

export const BROWSER_WIDTH = 600

// usePanes is which side panes show. A narrow window can't fit them beside the session,
// so there they float when asked for, and what you chose for a wide window is kept.
export function usePanes(): Panes {
  const noRail = useMedia('(max-width: 1040px)')
  const noSidebar = useMedia('(max-width: 760px)')
  const [sidebar, setSidebar] = useStored('omni.sidebar', true)
  const [rail, setRail] = useStored('omni.rail', true)
  const [sidebarOver, setSidebarOver] = useState(false)
  const [railOver, setRailOver] = useState(false)
  const [browser, setBrowser] = useStored('omni.browser', false)
  const [browserWidth, setBrowserWidth] = useStored('omni.browserWidth', BROWSER_WIDTH)
  const [document, setDocument] = useStored('omni.document', false)
  const [documentWidth, setDocumentWidth] = useStored('omni.documentWidth', BROWSER_WIDTH)
  // Opening one side pane closes the other: they share the rail's place.
  const showBrowser = (on: boolean) => {
    if (on) setDocument(false)
    setBrowser(on)
  }
  const showDocument = (on: boolean) => {
    if (on) setBrowser(false)
    setDocument(on)
  }
  return {
    sidebar: noSidebar ? sidebarOver : sidebar,
    sidebarOver: noSidebar && sidebarOver,
    rail: (noRail ? railOver : rail) && !browser && !document,
    railOver: noRail && railOver,
    toggleSidebar: () => (noSidebar ? setSidebarOver(!sidebarOver) : setSidebar(!sidebar)),
    // Asking for the details while a side pane is open swaps one for the other.
    toggleRail: () => {
      if (browser || document) {
        setBrowser(false)
        setDocument(false)
        if (noRail) setRailOver(true)
        else setRail(true)
      } else if (noRail) setRailOver(!railOver)
      else setRail(!rail)
    },
    browser,
    browserOver: noRail && browser,
    toggleBrowser: () => showBrowser(!browser),
    showBrowser,
    browserWidth,
    setBrowserWidth,
    document,
    documentOver: noRail && document,
    toggleDocument: () => showDocument(!document),
    showDocument,
    documentWidth,
    setDocumentWidth,
  }
}
