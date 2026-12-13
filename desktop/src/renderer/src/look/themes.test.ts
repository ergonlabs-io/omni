import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'
import { parseColor } from './colors'
import { checkContrast, parseThemes, THEME_IDS, THEMES, themeTokens } from './themes'

const dir = join(import.meta.dirname, '..')
const css = { tokens: readFileSync(join(dir, 'tokens.css'), 'utf8'), themes: readFileSync(join(dir, 'themes.css'), 'utf8') }

describe('themes', () => {
  it('ship 4 to 6, each defined in css', () => {
    expect(THEME_IDS.length).toBeGreaterThanOrEqual(4)
    expect(THEME_IDS.length).toBeLessThanOrEqual(6)
    const known = { ...parseThemes(css.tokens), ...parseThemes(css.themes) }
    for (const id of THEME_IDS) expect(Object.keys(known), id).toContain(id)
    expect(THEMES.map((t) => t.id)).toEqual([...THEME_IDS])
  })

  it.each(THEME_IDS)('%s sets every colour, font and radius token the base has', (id) => {
    const base = themeTokens('dark', css)
    const t = themeTokens(id, css)
    for (const name of Object.keys(base)) expect(t[name], `${id} ${name}`).toBeTruthy()
  })

  it.each(THEME_IDS)('%s meets WCAG AA for text, controls and state colours', (id) => {
    const failures = checkContrast(themeTokens(id, css), id)
    expect(failures.map((f) => `${f.why}: ${f.fg} on ${f.bg} is ${f.ratio?.toFixed(2)}, needs ${f.min}`)).toEqual([])
  })

  it('actually fails a theme that is too faint', () => {
    const t = { ...themeTokens('dark', css), '--text-3': '#444444' }
    expect(checkContrast(t, 'dark').length).toBeGreaterThan(0)
  })

  it('terminal uses a bundled monospace face, and no theme names a font that is not shipped', () => {
    expect(themeTokens('terminal', css)['--sans']).toContain('JetBrains Mono')
    for (const id of THEME_IDS) for (const name of ['--sans', '--mono']) expect(themeTokens(id, css)[name], `${id} ${name}`).toMatch(/Inter|JetBrains Mono/)
  })

  it('loads nothing from the network', () => {
    expect(css.themes + css.tokens).not.toMatch(/https?:|@import|url\(/)
  })

  // Clear's reason to exist: running, needs you and failed stay apart for people with
  // red-green colour blindness. Simulated with the Machado et al. (2009) matrices for
  // deuteranopia and protanopia (severity 1.0), then compared as plain distance in sRGB.
  it('clear keeps its three state colours apart under red-green colour blindness', () => {
    const sims = {
      deuteranopia: [[0.367322, 0.860646, -0.227968], [0.280085, 0.672501, 0.047413], [-0.01182, 0.04294, 0.968881]],
      protanopia: [[0.152286, 1.052583, -0.204868], [0.114503, 0.786281, 0.099216], [-0.003882, -0.048116, 1.051998]],
    }
    const t = themeTokens('clear', css)
    const rgb = (n: string) => {
      const c = parseColor(t[n] ?? '')
      return [c?.r ?? 0, c?.g ?? 0, c?.b ?? 0]
    }
    const states = ['--green', '--amber', '--red']
    for (const m of Object.values(sims)) {
      const seen = states.map((n) => m.map((row) => row.reduce((a, k, i) => a + k * (rgb(n)[i] ?? 0), 0)))
      for (let i = 0; i < 3; i++)
        for (let j = i + 1; j < 3; j++) expect(Math.hypot(...(seen[i] ?? []).map((v, k) => v - (seen[j]?.[k] ?? 0)))).toBeGreaterThan(50)
    }
  })
})
