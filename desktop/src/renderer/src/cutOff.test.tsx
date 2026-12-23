import { readdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { Settings } from './Settings'

// What opens from a row is cut off if the row hides what overflows, and what sits in a page
// that scrolls goes with it. No test here lays a page out, so these hold the styles and the
// markup to what keeps a menu whole and a close button in reach.

const css = readFileSync(join(__dirname, 'styles.css'), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')
const rules = [...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)].map((m) => ({ selectors: m[1]!.split(',').map((s) => s.trim()), body: m[2]! }))
const bodyOf = (selector: string) => rules.filter((r) => r.selectors.includes(selector)).map((r) => r.body).join(' ')

describe('a menu opened from a row', () => {
  // The row each menu is in, and what is round it. A new menu has to be added here, and looked at.
  const rows: Record<string, string[]> = {
    'ModelMenu.tsx': ['.facts', '.comp-col', '.comp', '.main', '.session-main', '.session'],
    'SessionView.tsx': ['.bar', '.session'],
    'DiffView.tsx': ['.diff-head', '.diff', '.session-main', '.session'],
    'DocumentPane.tsx': ['.document-title', '.browser-head', '.browser', '.document', '.session-main', '.session'],
  }

  it('is in a row that hides nothing', () => {
    const files = readdirSync(__dirname).filter((f) => f.endsWith('.tsx') && !f.endsWith('.test.tsx') && /<Menu\s/.test(readFileSync(join(__dirname, f), 'utf8')))
    expect(files.sort()).toEqual(Object.keys(rows).sort())
    for (const row of ['.menu-box', ...Object.values(rows).flat()]) expect(bodyOf(row), row).not.toMatch(/overflow(-[xy])?:/)
  })

  it('opens upwards at the bottom of the window, and the facts beside it still shorten', () => {
    expect(bodyOf('.facts .menu')).toMatch(/top: auto; bottom: calc\(100% \+ 6px\)/)
    expect(bodyOf('.menu')).toMatch(/max-height: 320px; overflow: auto/)
    expect(bodyOf('.facts span')).toMatch(/min-width: 0; overflow: hidden; text-overflow: ellipsis/)
  })
})

describe('Settings', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('keeps its close button out of the page that scrolls', () => {
    vi.stubGlobal('document', { activeElement: null }) // a dialog notes what had the focus
    const html = renderToStaticMarkup(<Settings api={undefined} start="providers" theme="system" onTheme={() => {}} onClose={() => {}} />)
    expect(html).toContain('aria-label="Close settings"')
    expect(html.indexOf('aria-label="Close settings"')).toBeLessThan(html.indexOf('class="set-body"'))
    expect(bodyOf('.set-body')).toMatch(/overflow: auto/)
    expect(bodyOf('.settings')).toMatch(/position: relative/)
    expect(bodyOf('.set-close')).toMatch(/position: absolute; z-index: 1/)
  })
})
