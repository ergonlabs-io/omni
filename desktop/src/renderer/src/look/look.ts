import { useSyncExternalStore } from 'react'
import { compileSkin } from './compile'
import { isThemeId, themeScheme, type ThemeChoice, type ThemeId } from './themes'
import type { Skin } from './skin'

// What a person chose for how the app looks, kept on this machine. Theme and skin and the
// motion setting are three keys in localStorage, so that boot.js (the plain script in the
// head) can set the right theme before the first paint. Storage can fail or be empty, and
// the app then looks like the system's light or dark and moves as it always did.
export type Look = {
  theme: ThemeChoice
  skin: string | undefined
  skinBase: ThemeId | undefined // the theme the skin extends, kept so boot.js can set it without loading skins
  reduceMotion: boolean
}

const K = { theme: 'omni.theme', skin: 'omni.skin', skinBase: 'omni.skinBase', motion: 'omni.reduceMotion' }

type Store = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>

const read = (s: Store | undefined, key: string): unknown => {
  try {
    const raw = s?.getItem(key)
    return raw == null ? undefined : JSON.parse(raw)
  } catch {
    return undefined
  }
}
const write = (s: Store | undefined, key: string, value: unknown) => {
  try {
    if (value === undefined) s?.removeItem(key)
    else s?.setItem(key, JSON.stringify(value))
  } catch {
    // It only means this isn't remembered.
  }
}

export const SKIN_ID = /^[a-z][a-z0-9-]{1,31}$/

export function loadLook(s: Store | undefined): Look {
  const theme = read(s, K.theme)
  const skin = read(s, K.skin)
  const base = read(s, K.skinBase)
  const skinOk = typeof skin === 'string' && SKIN_ID.test(skin) && isThemeId(base)
  return {
    theme: isThemeId(theme) ? theme : 'system',
    skin: skinOk ? skin : undefined,
    skinBase: skinOk ? (base as ThemeId) : undefined,
    reduceMotion: read(s, K.motion) === true,
  }
}

export function saveLook(s: Store | undefined, look: Look): void {
  write(s, K.theme, look.theme === 'system' ? undefined : look.theme)
  write(s, K.skin, look.skin)
  write(s, K.skinBase, look.skin ? look.skinBase : undefined)
  write(s, K.motion, look.reduceMotion ? true : undefined)
}

export type Resolved = { theme: ThemeId; skin: string | undefined; motion: 'reduce' | undefined }

// resolveLook is what ends up on the root. A skin brings the theme it extends, and the
// system's light or dark only decides when nothing was chosen.
export function resolveLook(look: Look, systemDark: boolean, osReducesMotion = false): Resolved {
  const theme: ThemeId = look.skin && look.skinBase ? look.skinBase : look.theme === 'system' ? (systemDark ? 'dark' : 'light') : look.theme
  return { theme, skin: look.skin, motion: look.reduceMotion || osReducesMotion ? 'reduce' : undefined }
}

type Root = { dataset: Record<string, string | undefined>; style?: unknown }
type Doc = { documentElement: Root; getElementById: (id: string) => { textContent: string | null } | null; head: { appendChild: (n: unknown) => unknown }; createElement: (tag: string) => { id: string; textContent: string | null } }

// applyLook sets the attributes and the one skin stylesheet on a document.
export function applyLook(doc: Doc, r: Resolved, skin?: Skin): void {
  const d = doc.documentElement.dataset
  d.theme = r.theme
  if (r.skin && skin) d.skin = r.skin
  else delete d.skin
  if (r.motion) d.motion = r.motion
  else delete d.motion
  let el = doc.getElementById('skin-style')
  if (!el) {
    const made = doc.createElement('style')
    made.id = 'skin-style'
    doc.head.appendChild(made)
    el = made
  }
  el.textContent = skin ? compileSkin(skin) : ''
}

// The store: one Look for the window, and the skins loaded so far.
let state: Look = { theme: 'system', skin: undefined, skinBase: undefined, reduceMotion: false }
let skins: Skin[] = []
let started = false
const listeners = new Set<() => void>()
const emit = () => listeners.forEach((l) => l())
const storage = (): Store | undefined => {
  try {
    return window.localStorage
  } catch {
    return undefined
  }
}
const media = (q: string) => window.matchMedia(q)

function redraw() {
  const r = resolveLook(state, media('(prefers-color-scheme: dark)').matches, media('(prefers-reduced-motion: reduce)').matches)
  applyLook(document as unknown as Doc, r, skins.find((s) => s.manifest.id === r.skin))
  emit()
}

// startLook runs before the first render. forced is a ?theme= from the URL, which previews use.
export function startLook(forced?: string | null): void {
  state = loadLook(storage())
  if (isThemeId(forced)) state = { ...state, theme: forced, skin: undefined, skinBase: undefined }
  if (!started) {
    started = true
    for (const q of ['(prefers-color-scheme: dark)', '(prefers-reduced-motion: reduce)']) media(q).addEventListener('change', redraw)
  }
  redraw()
}

// setSkins gives the store the skins that passed validation. A remembered skin that is not
// among them (it was removed, or no longer validates) is dropped, and the theme stays.
export function setSkins(next: Skin[]): void {
  skins = next
  if (state.skin && !skins.some((s) => s.manifest.id === state.skin)) state = { ...state, skin: undefined, skinBase: undefined }
  redraw()
}

export function setLook(change: Partial<Look>): void {
  state = { ...state, ...change }
  saveLook(storage(), state)
  redraw()
}

export function chooseSkin(skin: Skin | undefined): void {
  setLook({ skin: skin?.manifest.id, skinBase: skin?.manifest.extends })
}

const subscribe = (l: () => void) => {
  listeners.add(l)
  return () => void listeners.delete(l)
}
export const useLook = (): Look => useSyncExternalStore(subscribe, () => state)
export const useSkins = (): Skin[] => useSyncExternalStore(subscribe, () => skins)

// The scheme the screen is drawn in, for things that ask whether it is dark.
export function useScheme(): 'dark' | 'light' {
  return themeScheme(resolveLook(useLook(), media('(prefers-color-scheme: dark)').matches).theme)
}
