import { over, parseColor, ratioOn } from './colors'
import tokensCss from '../tokens.css?raw'
import themesCss from '../themes.css?raw'

// The built-in themes. The values live in tokens.css and themes.css, which is what the app
// draws from. This file reads those same two files, so the contrast checks, the skin
// loader and the screen all see one set of numbers.
export const THEME_IDS = ['dark', 'light', 'mocha', 'terminal', 'clear', 'contrast'] as const
export type ThemeId = (typeof THEME_IDS)[number]
export type ThemeChoice = ThemeId | 'system'

export const THEMES: { id: ThemeId; name: string; scheme: 'dark' | 'light'; note: string }[] = [
  { id: 'dark', name: 'Dark', scheme: 'dark', note: 'The original look.' },
  { id: 'light', name: 'Light', scheme: 'light', note: 'The same look, in daylight.' },
  { id: 'mocha', name: 'Mocha', scheme: 'dark', note: 'Warm pastel dark, rounder corners, a peach accent.' },
  { id: 'terminal', name: 'Green on black', scheme: 'dark', note: 'Phosphor green on black, in one monospace face.' },
  { id: 'clear', name: 'Clear', scheme: 'dark', note: 'Colour-blind safe: blue, orange and pink mark the states.' },
  { id: 'contrast', name: 'High contrast', scheme: 'dark', note: 'Black and white, strong edges. Text passes AAA.' },
]

export const isThemeId = (v: unknown): v is ThemeId => typeof v === 'string' && (THEME_IDS as readonly string[]).includes(v)
export const themeScheme = (id: ThemeId) => THEMES.find((t) => t.id === id)?.scheme ?? 'dark'

export type Tokens = Record<string, string>

const strip = (css: string) => css.replace(/\/\*[\s\S]*?\*\//g, '')

// parseThemes reads `[data-theme='x'] { --a: b; }` blocks. The block selected as :root is
// the dark theme, the base every other one starts from.
export function parseThemes(css: string): Record<string, Tokens> {
  const out: Record<string, Tokens> = {}
  for (const m of strip(css).matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
    const selectors = (m[1] ?? '').split(',').map((s) => s.trim())
    const tokens: Tokens = {}
    for (const d of (m[2] ?? '').split(';')) {
      const i = d.indexOf(':')
      if (i < 0) continue
      const name = d.slice(0, i).trim()
      if (name.startsWith('--')) tokens[name] = d.slice(i + 1).trim()
    }
    for (const sel of selectors) {
      const id = /^\[data-theme='([a-z]+)'\]$/.exec(sel)?.[1] ?? (sel === ':root' ? 'dark' : undefined)
      if (id) out[id] = { ...out[id], ...tokens }
    }
  }
  return out
}

let cached: Record<string, Tokens> | undefined

// themeTokens is every token of a theme: the dark base, then the theme's own.
export function themeTokens(id: ThemeId, css?: { tokens: string; themes: string }): Tokens {
  const all = css ? { ...parseThemes(css.tokens), ...parseThemes(css.themes) } : (cached ??= { ...parseThemes(tokensCss), ...parseThemes(themesCss) })
  return { ...(all.dark as Tokens), ...(id === 'dark' ? {} : all[id]) }
}

export type Pair = { fg: string; bg: string; min: number; why: string }

const SURFACES = ['--sidebar', '--inset', '--canvas', '--surface', '--bubble', '--overlay']

// contrastPairs is what every theme must meet. Body text and controls pass AA (4.5:1 for
// text, 3:1 for a focus ring, the one non-text mark that is always needed). The state
// colours are used as text and icons, so they pass 4.5:1 too. The contrast theme is held
// to AAA for text.
export function contrastPairs(id: string): Pair[] {
  const aaa = id === 'contrast'
  const pairs: Pair[] = []
  for (const fg of ['--text', '--text-2', '--text-3']) for (const bg of SURFACES) pairs.push({ fg, bg, min: aaa ? 7 : 4.5, why: 'body text' })
  pairs.push({ fg: '--on-solid', bg: '--solid', min: aaa ? 7 : 4.5, why: 'label on a solid control' })
  for (const fg of ['--green', '--amber', '--red']) for (const bg of ['--sidebar', '--canvas', '--surface', '--bubble']) pairs.push({ fg, bg, min: 4.5, why: 'state colour as text' })
  pairs.push({ fg: '--focus', bg: '--canvas', min: 3, why: 'focus ring' }, { fg: '--focus', bg: '--surface', min: 3, why: 'focus ring' })
  if (aaa) pairs.push({ fg: '--line-strong', bg: '--canvas', min: 3, why: 'control edge' })
  return pairs
}

export type Failure = { fg: string; bg: string; ratio: number | undefined; min: number; why: string }

// checkContrast returns the pairs a token set fails, or none.
export function checkContrast(tokens: Tokens, id: string): Failure[] {
  const failures: Failure[] = []
  for (const p of contrastPairs(id)) {
    const fg = tokens[p.fg]
    const bg = tokens[p.bg]
    const ratio = fg && bg ? ratioOn(fg, bg) : undefined
    if (ratio === undefined || ratio < p.min) failures.push({ ...p, ratio })
  }
  return failures
}

// solidOf resolves a token to opaque colour over the canvas, for the skin checks.
export function opaque(tokens: Tokens, name: string): { r: number; g: number; b: number; a: number } | undefined {
  const c = parseColor(tokens[name] ?? '')
  const bg = parseColor(tokens['--canvas'] ?? '')
  return c && bg ? over(c, bg) : undefined
}
