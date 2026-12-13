import { describe, expect, it } from 'vitest'
import { compileSkin } from './compile'
import { inSeason, loadSkin, sha256, type SkinFiles } from './skin'
import { sanitizeSvg } from './svg'
import { bundled, readSkinFiles } from './testSkins'

const wrap = (inner: string, attrs = '') => `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"${attrs}>${inner}</svg>`
const GOOD = wrap('<rect x="1" y="1" width="8" height="8" fill="#ff8a1f"/>')
const enc = (s: string) => new TextEncoder().encode(s)

describe('SVG sanitiser', () => {
  it('accepts art and rebuilds it from the parsed tree', () => {
    const r = sanitizeSvg(`<svg viewBox="0 0 10 10"> <defs><linearGradient id="a"><stop offset="0" stop-color="#fff"/></linearGradient></defs><path d="M1 1L9 9" stroke="url(#a)" fill="none"/></svg>`)
    expect(r).toMatchObject({ ok: true })
    if (r.ok) expect(r.svg).toBe('<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><defs><linearGradient id="a"><stop offset="0" stop-color="#fff"/></linearGradient></defs><path d="M1 1L9 9" stroke="url(#a)" fill="none"/></svg>')
  })

  it('reports the colours a shape can draw, black included when nothing sets one', () => {
    const r = sanitizeSvg(wrap('<circle cx="5" cy="5" r="2"/><rect width="2" height="2" fill="#AABBCC"/>'))
    expect(r.ok && r.colors.sort()).toEqual(['#000000', '#aabbcc'])
  })

  const hostile: [string, string][] = [
    ['a script', wrap('<script>alert(1)</script>')],
    ['an upper-case script', wrap('<SCRIPT>alert(1)</SCRIPT>')],
    ['a foreignObject', wrap('<foreignObject width="10" height="10"><div>hi</div></foreignObject>')],
    ['an event attribute', wrap('<rect width="1" height="1" onload="alert(1)"/>')],
    ['an onclick on the root', wrap('', ' onclick="alert(1)"')],
    ['an external image', wrap('<image href="https://example.com/a.png" width="1" height="1"/>')],
    ['an external use', wrap('<use href="https://example.com/a.svg#x"/>')],
    ['a javascript: href', wrap('<use href="javascript:alert(1)"/>')],
    ['an xlink:href', wrap('<use xlink:href="#a"/>')],
    ['a remote paint', wrap('<rect width="1" height="1" fill="url(https://example.com/x)"/>')],
    ['a data: paint', wrap('<rect width="1" height="1" fill="url(data:image/svg+xml;base64,AAAA)"/>')],
    ['a style element', wrap('<style>rect{fill:red}</style>')],
    ['a style attribute', wrap('<rect width="1" height="1" style="fill:url(https://x)"/>')],
    ['a class', wrap('<rect width="1" height="1" class="x"/>')],
    ['an animation', wrap('<rect width="1" height="1"><animate attributeName="x" to="2"/></rect>')],
    ['a set', wrap('<set attributeName="onload" to="alert(1)"/>')],
    ['text', wrap('<text x="1" y="1">hi</text>')],
    ['loose text', wrap('hello')],
    ['an entity', wrap('<rect width="1" height="1" fill="&#35;fff"/>')],
    ['a doctype', `<!DOCTYPE svg [<!ENTITY x "y">]>${GOOD}`],
    ['a comment', wrap('<!-- hi --><rect width="1" height="1"/>')],
    ['CDATA', wrap('<![CDATA[x]]>')],
    ['a processing instruction', `<?xml version="1.0"?>${GOOD}`],
    ['an unquoted attribute', wrap('<rect width=1 height="1"/>')],
    ['a single-quoted attribute', wrap(`<rect width='1' height="1"/>`)],
    ['a repeated attribute', wrap('<rect width="1" width="2" height="1"/>')],
    ['an unknown attribute', wrap('<rect width="1" height="1" data-x="1"/>')],
    ['a tag inside a tag', wrap('<rect width="1" <script> height="1"/>')],
    ['mismatched tags', wrap('<g><rect width="1" height="1"/></rect>')],
    ['an unclosed element', '<svg viewBox="0 0 1 1"><g>'],
    ['two roots', `${GOOD}${GOOD}`],
    ['a root that is not svg', '<g><rect width="1" height="1"/></g>'],
    ['no viewBox', '<svg xmlns="http://www.w3.org/2000/svg"></svg>'],
    ['a wrong namespace', '<svg xmlns="http://evil.example/svg" viewBox="0 0 1 1"/>'],
    ['a reference to nothing', wrap('<rect width="1" height="1" fill="url(#nope)"/>')],
    ['a use cycle', wrap('<g id="a"><use href="#b"/></g><g id="b"><use href="#a"/></g>')],
    ['a use bomb', wrap('<g id="a"><use href="#a"/></g><use href="#a"/>')],
    ['a repeated id', wrap('<g id="a"/><g id="a"/>')],
    ['a path with letters it should not have', wrap('<path d="M0 0 x alert(1)"/>')],
    ['a bidi control', wrap('<rect width="1" height="1" fill="#fff"/>‮')],
    ['a null byte', wrap('<rect width="1" height="1"/>\u0000')],
    ['too many elements', wrap('<rect width="1" height="1"/>'.repeat(401))],
    ['too much nesting', wrap('<g>'.repeat(13) + '</g>'.repeat(13))],
    ['a huge file', wrap(`<path d="M0 0${' L1 1'.repeat(6000)}"/>`)],
  ]
  it.each(hostile)('refuses %s', (_, svg) => {
    const r = sanitizeSvg(svg)
    expect(r.ok).toBe(false)
    if (!r.ok) expect(r.reason.length).toBeGreaterThan(3)
  })
})

// A one-asset skin to break in one way at a time.
async function build(over: Record<string, unknown> = {}, files?: SkinFiles) {
  const bytes = enc(GOOD)
  const manifest = {
    schema: 1, id: 'test-skin', name: 'Test', description: 'A test skin.', version: 1, extends: 'dark',
    art: { empty: { asset: 'art.svg', size: 100, opacity: 1 } },
    assets: { 'art.svg': { sha256: await sha256(bytes) } },
    ...over,
  }
  return loadSkin(manifest, files ?? { 'art.svg': { bytes } })
}
const reason = (l: Awaited<ReturnType<typeof build>>) => (l.ok ? '' : l.reason)

describe('manifest validation', () => {
  it('accepts a small, valid skin', async () => {
    expect(await build()).toMatchObject({ ok: true })
  })

  it.each([
    ['an unknown field', { script: 'alert(1)' }, 'not allowed'],
    ['a css field', { css: 'body{display:none}' }, 'not allowed'],
    ['a selector in the pattern', { pattern: { asset: 'art.svg', size: 50, opacity: 0.1, selector: 'body' } }, 'not allowed'],
    ['a url in art', { art: { empty: { asset: 'https://example.com/a.svg', size: 100, opacity: 1 } } }, 'asset'],
    ['a path out of the folder', { art: { empty: { asset: '../../x.svg', size: 100, opacity: 1 } } }, 'asset'],
    ['a data: asset', { art: { empty: { asset: 'data:image/svg+xml,x', size: 100, opacity: 1 } } }, 'asset'],
    ['html in the name', { name: '<img src=x onerror=alert(1)>' }, 'name'],
    ['an unknown theme', { extends: 'neon' }, 'extends'],
    ['a bad id', { id: 'Bad Id!' }, 'id'],
    ['a schema from the future', { schema: 2 }, 'schema'],
    ['an art slot that does not exist', { art: { everywhere: { asset: 'art.svg', size: 100, opacity: 1 } } }, 'not allowed'],
    ['art too large for its slot', { art: { composer: { asset: 'art.svg', size: 300, opacity: 1 } } }, 'size'],
    ['art nearly invisible', { art: { empty: { asset: 'art.svg', size: 100, opacity: 0.01 } } }, 'opacity'],
    ['an animation that is not a preset', { art: { empty: { asset: 'art.svg', size: 100, opacity: 1, animation: 'spin 1s, x' } } }, 'animation'],
    ['a token that is not allowed', { tokens: { canvas: '#ffffff' } }, 'not allowed'],
    ['a token that is not a colour', { tokens: { solid: 'url(https://x)' } }, 'colour'],
    ['a bad season', { season: { from: '13-40', to: '01-01' } }, 'season'],
    ['a font from a url', { font: { asset: 'https://x/f.woff2', family: 'X', use: 'display' } }, 'asset'],
    ['a font family that carries css', { font: { asset: 'f.woff2', family: 'x";}body{display:none', use: 'display' }, assets: { 'art.svg': { sha256: 'a'.repeat(64) }, 'f.woff2': { sha256: 'b'.repeat(64) } } }, 'family'],
    ['an asset nothing uses', { assets: { 'art.svg': { sha256: 'a'.repeat(64) }, 'extra.svg': { sha256: 'b'.repeat(64) } } }, 'not used'],
    ['an asset with a bad hash', { assets: { 'art.svg': { sha256: 'nothex' } } }, 'sha256'],
  ])('refuses %s', async (_, over, why) => {
    const r = await build(over)
    expect(r.ok).toBe(false)
    expect(reason(r)).toContain(why)
  })

  it('refuses a file whose bytes do not match the manifest', async () => {
    const r = await build({}, { 'art.svg': { bytes: enc(wrap('<rect width="2" height="2" fill="#fff"/>')) } })
    expect(reason(r)).toContain('sha256')
  })
  it('refuses a file the manifest does not declare', async () => {
    const r = await build({}, { 'art.svg': { bytes: enc(GOOD) }, 'sneaky.svg': { bytes: enc(GOOD) } })
    expect(reason(r)).toContain('does not declare')
  })
  it('refuses a missing file', async () => {
    expect(reason(await build({}, {}))).toContain('missing')
  })
  it('refuses an SVG with script in it, with the reason', async () => {
    const evil = enc(wrap('<script>alert(1)</script>'))
    const r = await build({ assets: { 'art.svg': { sha256: await sha256(evil) } } }, { 'art.svg': { bytes: evil } })
    expect(reason(r)).toContain('<script> is not allowed')
  })
  it('refuses a PNG that is not a PNG, and a WOFF2 that is not a WOFF2', async () => {
    const fake = enc('<html>not a png</html>')
    const png = await build({ art: { empty: { asset: 'x.png', size: 100, opacity: 1 } }, assets: { 'x.png': { sha256: await sha256(fake) } } }, { 'x.png': { bytes: fake } })
    expect(reason(png)).toContain('not a PNG')
    const font = await build({ font: { asset: 'x.woff2', family: 'X', use: 'display' }, art: { empty: { asset: 'art.svg', size: 100, opacity: 1 } }, assets: { 'art.svg': { sha256: await sha256(enc(GOOD)) }, 'x.woff2': { sha256: await sha256(fake) } } }, { 'art.svg': { bytes: enc(GOOD) }, 'x.woff2': { bytes: fake, url: '/x.woff2' } })
    expect(reason(font)).toContain('not a WOFF2')
  })
  it('refuses colours that take text below AA', async () => {
    const r = await build({ tokens: { 'on-solid': '#ffffff', solid: '#ffffff' } })
    expect(reason(r)).toContain('--on-solid on --solid')
  })
  it('refuses a pattern bright enough to hurt text, and accepts the quiet one', async () => {
    const bright = enc(wrap('<rect width="10" height="10" fill="#ffffff"/>'))
    const files = { 'art.svg': { bytes: enc(GOOD) }, 'p.svg': { bytes: bright } }
    const assets = { 'art.svg': { sha256: await sha256(enc(GOOD)) }, 'p.svg': { sha256: await sha256(bright) } }
    const loud = await build({ extends: 'dark', pattern: { asset: 'p.svg', size: 50, opacity: 0.2 }, assets }, files)
    expect(reason(loud)).toContain('pattern takes')
    expect(await build({ extends: 'dark', pattern: { asset: 'p.svg', size: 50, opacity: 0.02 }, assets }, files)).toMatchObject({ ok: true })
  })
})

describe('a bundled font’s address', () => {
  const font = async (url: string) => {
    const fake = enc('wOF2....')
    return build({ font: { asset: 'x.woff2', family: 'X', use: 'display' }, art: { empty: { asset: 'art.svg', size: 100, opacity: 1 } }, assets: { 'art.svg': { sha256: await sha256(enc(GOOD)) }, 'x.woff2': { sha256: await sha256(fake) } } }, { 'art.svg': { bytes: enc(GOOD) }, 'x.woff2': { bytes: fake, url } })
  }
  it.each(['app://omni/assets/pixel-DHWb1uRH.woff2', 'file:///app/out/renderer/assets/pixel-DHWb1uRH.woff2', './assets/p.woff2', '/assets/p.woff2', 'http://localhost:5173/src/p.woff2'])('takes %s', async (u) => {
    expect(await font(u)).toMatchObject({ ok: true })
  })
  it.each(['javascript:alert(1)', 'app://omni.example/f.woff2', 'app://other/f.woff2', 'data:font/woff2;base64,AAAA', 'https://example.com/f.woff2', '/a.woff2");}body{display:none;/*', 'blob:x'])('refuses %s', async (u) => {
    expect((await font(u)).ok).toBe(false)
  })
})

describe('seasons', () => {
  it('suggests inside the window, including one that wraps the new year, and never without one', () => {
    const w = { from: '10-15', to: '11-01' }
    expect(inSeason(w, new Date(2026, 9, 20))).toBe(true)
    expect(inSeason(w, new Date(2026, 10, 2))).toBe(false)
    const wrap = { from: '12-01', to: '01-06' }
    expect(inSeason(wrap, new Date(2026, 11, 25))).toBe(true)
    expect(inSeason(wrap, new Date(2027, 0, 3))).toBe(true)
    expect(inSeason(wrap, new Date(2027, 5, 3))).toBe(false)
    expect(inSeason(undefined, new Date())).toBe(false)
  })
})

describe('the bundled skins', () => {
  it('are the four starters, each valid, with art and a season where it has one', async () => {
    const { loaded, skins } = await bundled()
    expect(loaded.filter((l) => !l.ok)).toEqual([])
    expect(skins.map((s) => s.manifest.id).sort()).toEqual(['arcade', 'christmas', 'diwali', 'halloween'])
    for (const s of skins) {
      expect(Object.keys(s.manifest.art ?? {}).length, s.manifest.id).toBeGreaterThanOrEqual(2)
      expect(s.manifest.pattern, s.manifest.id).toBeTruthy()
    }
    expect(skins.find((s) => s.manifest.id === 'arcade')?.manifest.font?.family).toBe('Omni Pixel')
    expect(skins.find((s) => s.manifest.id === 'arcade')?.manifest.season).toBeUndefined()
  })

  it('compile to styles that name no remote address, no script and no selector of their own', async () => {
    const { skins } = await bundled()
    for (const s of skins) {
      const css = compileSkin(s)
      expect(css, s.manifest.id).not.toMatch(/https?:|javascript:|expression\(|@import|<script|<style/i)
      for (const u of css.matchAll(/url\("([^"]*)"\)/g)) expect(u[1], s.manifest.id).toMatch(/^data:image\/(svg\+xml|png)[,;]|^\/assets\//)
      expect(css.replace(/url\("[^"]*"\)/g, ''), s.manifest.id).not.toContain('url(')
      expect(css.split('\n').filter((l) => l.startsWith('html') || l.startsWith('@')).length).toBe(css.split('\n').length)
    }
  })

  it('show the person’s art only in the places the app keeps clear', async () => {
    const { skins } = await bundled()
    for (const s of skins) {
      const css = compileSkin(s)
      const selectors = [...css.matchAll(/^html[^{]*\{/gm)].map((m) => m[0])
      for (const sel of selectors) expect(sel, s.manifest.id).toMatch(/\.side-bar|\.home-col\.start|\.comp-col|body::before|\bh1\b|\bh2\b|\bh3\b|\.set-head|^html\[data-skin="[a-z-]+"\]\{$/)
    }
  })

  it('ship a font whose bytes are WOFF2, and a hash for every file', async () => {
    const { manifest, files } = readSkinFiles('arcade')
    const f = files['pixel.woff2']?.bytes
    expect(f && String.fromCharCode(...f.slice(0, 4))).toBe('wOF2')
    expect(Object.keys((manifest as { assets: object }).assets)).toContain('pixel.woff2')
  })

  it('keep every svg under the limit the schema sets', async () => {
    for (const id of ['arcade', 'christmas', 'diwali', 'halloween']) {
      for (const [name, f] of Object.entries(readSkinFiles(id).files)) if (name.endsWith('.svg')) expect((f.bytes as Uint8Array).length, `${id}/${name}`).toBeLessThan(24 * 1024)
    }
  })
})
