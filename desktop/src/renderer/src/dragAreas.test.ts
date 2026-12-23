import { readdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'

// macOS takes every press in a drag area, whatever is drawn over it, and a click made by a
// script never meets that. So these read the stylesheet and hold its rules to what keeps a
// panel's clicks: few drag areas, all at the top, all off while something is open over them.

const css = readFileSync(join(__dirname, 'styles.css'), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')
const rules = [...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)].map((m) => ({
  selectors: m[1]!.split(',').map((s) => s.trim()),
  body: m[2]!,
}))
const having = (declaration: RegExp) => rules.filter((r) => declaration.test(r.body))
const selectors = (found: typeof rules) => found.flatMap((r) => r.selectors).sort()

describe('window drag areas', () => {
  const strips = ['.bar', '.home::before', '.side-bar']

  it('are only the strips at the top, each as tall as the title bar', () => {
    const drags = having(/app-region:(?!\s*(no-drag|initial);)/)
    expect(selectors(drags)).toEqual(strips)
    // A variable here computes to nothing in Chromium, so the window would stop moving.
    for (const r of drags) expect(r.body).toMatch(/-webkit-app-region: drag;/)
    for (const s of strips) expect(rules.some((r) => r.selectors.includes(s) && /(^|[;\s])height: var\(--bar\)/.test(r.body)), s).toBe(true)
  })

  it('are off while a panel, a menu or a floating sidebar is over them', () => {
    const off = having(/app-region:\s*initial/).map((r) => r.selectors.join(', ')).find((s) => s.includes('.scrim'))
    expect(off).toBe('.app:has(.scrim, .menu) :is(.side-bar, .bar), .app:has(.scrim, .menu) .home::before, .side.over ~ * .bar, .side.over ~ .home::before')
  })

  it('are never under something fixed to the window', () => {
    for (const r of having(/position:\s*fixed/)) {
      const safe = r.selectors.includes('.scrim') || /app-region:\s*no-drag/.test(r.body)
      expect(safe, `${r.selectors.join()} needs -webkit-app-region: no-drag`).toBe(true)
    }
  })

  it('are off for every modal and every menu, because each uses the class the switch looks for', () => {
    const files = readdirSync(__dirname).filter((f) => f.endsWith('.tsx') && !f.endsWith('.test.tsx'))
    let modals = 0
    for (const f of files) {
      const lines = readFileSync(join(__dirname, f), 'utf8').split('\n')
      lines.forEach((line, i) => {
        if (/aria-modal=/.test(line)) {
          modals++
          expect(lines.slice(Math.max(0, i - 3), i + 1).join('\n'), `${f}:${i + 1}`).toMatch(/className="scrim[ "]/)
        }
        if (/role="menu"/.test(line)) expect(line, `${f}:${i + 1}`).toMatch(/className="menu[ "]/)
      })
    }
    expect(modals).toBeGreaterThan(0)
  })
})
