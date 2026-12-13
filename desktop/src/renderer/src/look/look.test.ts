import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'
import { applyLook, loadLook, resolveLook, saveLook, type Look } from './look'
import { compileSkin } from './compile'
import { bundled } from './testSkins'

const memory = () => {
  const m = new Map<string, string>()
  return { m, getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => void m.set(k, v), removeItem: (k: string) => void m.delete(k) }
}
const none: Look = { theme: 'system', skin: undefined, skinBase: undefined, reduceMotion: false }

describe('resolving a look', () => {
  it('follows the system until a theme is chosen, and then the choice wins', () => {
    expect(resolveLook(none, true).theme).toBe('dark')
    expect(resolveLook(none, false).theme).toBe('light')
    expect(resolveLook({ ...none, theme: 'mocha' }, true).theme).toBe('mocha')
  })
  it('gives a skin the theme it extends', () => {
    expect(resolveLook({ ...none, theme: 'light', skin: 'arcade', skinBase: 'terminal' }, false).theme).toBe('terminal')
  })
  it('reduces motion for the setting or for the OS', () => {
    expect(resolveLook(none, true).motion).toBeUndefined()
    expect(resolveLook({ ...none, reduceMotion: true }, true).motion).toBe('reduce')
    expect(resolveLook(none, true, true).motion).toBe('reduce')
  })
})

describe('persistence', () => {
  it('round-trips, and stores nothing for the defaults', () => {
    const s = memory()
    saveLook(s, none)
    expect(s.m.size).toBe(0)
    const look: Look = { theme: 'terminal', skin: 'halloween', skinBase: 'dark', reduceMotion: true }
    saveLook(s, look)
    expect(loadLook(s)).toEqual(look)
  })
  it('keeps what an older build stored as the theme', () => {
    const s = memory()
    s.setItem('omni.theme', '"light"')
    expect(loadLook(s).theme).toBe('light')
  })
  it('ignores values that are not valid, and storage that throws', () => {
    const s = memory()
    s.setItem('omni.theme', '"neon<script>"')
    s.setItem('omni.skin', '"<img onerror=x>"')
    s.setItem('omni.skinBase', '"dark"')
    s.setItem('omni.reduceMotion', '"yes"')
    expect(loadLook(s)).toEqual(none)
    const broken = { getItem: () => { throw new Error('blocked') }, setItem: () => { throw new Error('blocked') }, removeItem: () => { throw new Error('blocked') } }
    expect(loadLook(broken)).toEqual(none)
    expect(() => saveLook(broken, { ...none, theme: 'dark' })).not.toThrow()
    expect(loadLook(undefined)).toEqual(none)
  })
})

const fakeDoc = () => {
  const style = { id: '', textContent: '' as string | null }
  const dataset: Record<string, string | undefined> = {}
  return { dataset, style, doc: { documentElement: { dataset }, getElementById: () => style, head: { appendChild: () => undefined }, createElement: () => style } }
}

describe('applying a look', () => {
  it('sets theme, skin and motion on the root, and removes them again', async () => {
    const { skins } = await bundled()
    const arcade = skins.find((s) => s.manifest.id === 'arcade')!
    const { doc, dataset, style } = fakeDoc()
    applyLook(doc, { theme: 'terminal', skin: 'arcade', motion: 'reduce' }, arcade)
    expect(dataset).toMatchObject({ theme: 'terminal', skin: 'arcade', motion: 'reduce' })
    expect(style.textContent).toContain('html[data-skin="arcade"]')
    applyLook(doc, { theme: 'light', skin: undefined, motion: undefined })
    expect(dataset).toEqual({ theme: 'light' })
    expect(style.textContent).toBe('')
  })
})

describe('reduce motion', () => {
  it('keeps every skin animation out of the stylesheet unless motion is allowed', async () => {
    const { skins } = await bundled()
    for (const skin of skins) {
      const css = compileSkin(skin)
      const rules = css.split('\n')
      for (const line of rules) {
        if (!line.includes('animation')) continue
        expect(line, skin.manifest.id).toContain('@media (prefers-reduced-motion:no-preference)')
        expect(line, skin.manifest.id).toContain('html:not([data-motion="reduce"])')
      }
    }
  })
  it('has a rule for the setting, and for the OS, that stops all animation', () => {
    const themes = readFileSync(join(import.meta.dirname, '../themes.css'), 'utf8')
    const styles = readFileSync(join(import.meta.dirname, '../styles.css'), 'utf8')
    expect(themes).toMatch(/\[data-motion='reduce'\][\s\S]*animation: none !important/)
    expect(styles).toMatch(/prefers-reduced-motion: reduce[\s\S]*animation-duration: 0s !important/)
  })
})

describe('before first paint', () => {
  const boot = readFileSync(join(import.meta.dirname, '../../public/boot.js'), 'utf8')
  const run = (stored: Record<string, unknown>, dark: boolean) => {
    const dataset: Record<string, string> = {}
    const localStorage = { getItem: (k: string) => (k in stored ? JSON.stringify(stored[k]) : null) }
    new Function('document', 'localStorage', 'window', boot)({ documentElement: { dataset } }, localStorage, { matchMedia: () => ({ matches: dark }) })
    return dataset
  }
  it.each([
    [{}, true],
    [{}, false],
    [{ 'omni.theme': 'mocha' }, true],
    [{ 'omni.theme': 'light', 'omni.skin': 'arcade', 'omni.skinBase': 'terminal' }, false],
    [{ 'omni.theme': 'nope', 'omni.reduceMotion': true }, true],
    [{ 'omni.skin': '<x>', 'omni.skinBase': 'dark' }, true],
  ])('sets what resolveLook does for %j (system dark: %s)', (stored, dark) => {
    const set = run(stored, dark)
    const look = loadLook({ getItem: (k) => (k in stored ? JSON.stringify((stored as Record<string, unknown>)[k]) : null), setItem: () => {}, removeItem: () => {} })
    const want = resolveLook(look, dark)
    expect(set.theme).toBe(want.theme)
    expect(set.skin).toBe(want.skin)
    expect(set.motion).toBe(want.motion)
  })
})

describe('skins and the base theme', () => {
  it('every bundled skin loads', async () => {
    const { loaded } = await bundled()
    expect(loaded.filter((l) => !l.ok)).toEqual([])
    expect(loaded.length).toBe(4)
  })
})
