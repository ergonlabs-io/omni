import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { afterAll, describe, expect, it } from 'vitest'
import { assetPath, ORIGIN, PAGE_URL, PRIVILEGES, serveAsset } from './appProtocol'
import { CSP, withMeta } from './csp'
import { clipboardPng, clipboardText, externalURL, permits, rendererURL, staysOnPage, FROM_SOURCE, windowOptions } from './window'

describe('the window', () => {
  it('runs its page sandboxed and isolated, with no Node and no webviews', () => {
    const prefs = windowOptions('/app/preload/index.js', true).webPreferences
    expect(prefs).toMatchObject({
      preload: '/app/preload/index.js',
      contextIsolation: true,
      sandbox: true,
      nodeIntegration: false,
      nodeIntegrationInWorker: false,
      webSecurity: true,
      allowRunningInsecureContent: false,
      webviewTag: false,
    })
  })

  it('tells the page it runs from source only when it does', () => {
    expect(windowOptions('/p.js', true, true).webPreferences?.additionalArguments).toEqual([])
    expect(windowOptions('/p.js', true).webPreferences?.additionalArguments).toEqual([])
    expect(windowOptions('/p.js', true, false).webPreferences?.additionalArguments).toEqual([FROM_SOURCE])
  })

  it('takes a dev server from the environment only when run from source', () => {
    expect(rendererURL('http://localhost:5173', false)).toBe('http://localhost:5173')
    expect(rendererURL('https://evil.example', true)).toBeUndefined()
    expect(rendererURL(undefined, false)).toBeUndefined()
    expect(rendererURL('', false)).toBeUndefined()
  })

  it('stays on its one page', () => {
    expect(staysOnPage(PAGE_URL, PAGE_URL)).toBe(true)
    expect(staysOnPage(PAGE_URL, `${PAGE_URL}#gallery`)).toBe(true)
    expect(staysOnPage(PAGE_URL, 'https://example.com/')).toBe(false)
    expect(staysOnPage(PAGE_URL, 'file:///etc/passwd')).toBe(false)
    expect(staysOnPage(PAGE_URL, `${ORIGIN}/other.html`)).toBe(false)
    expect(staysOnPage('', PAGE_URL)).toBe(false)
  })

  it('grants no permission, from anywhere', () => {
    for (const p of ['media', 'geolocation', 'notifications', 'clipboard-read', 'clipboard-sanitized-write', 'fullscreen', 'openExternal', 'hid', 'serial', 'usb']) {
      expect(permits(p, ORIGIN), p).toBe(false)
      expect(permits(p, 'https://example.com'), p).toBe(false)
    }
  })

  it('hands the system only an https link', () => {
    expect(externalURL('https://example.com/a?b=1')).toBe('https://example.com/a?b=1')
    for (const bad of ['http://example.com', 'file:///Applications/Calculator.app', 'javascript:alert(1)', 'smb://host/share', 'https://user:pw@example.com/', 'not a url', 42, undefined]) {
      expect(externalURL(bad), String(bad)).toBeUndefined()
    }
  })

  it('writes the clipboard only with text or a PNG', () => {
    expect(clipboardText('hi')).toBe('hi')
    expect(clipboardText(42)).toBeUndefined()
    const png = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0])
    expect(clipboardPng(png)).toBe(png)
    expect(clipboardPng(new Uint8Array([1, 2, 3, 4, 5, 6, 7, 8, 9]))).toBeUndefined()
    expect(clipboardPng('png')).toBeUndefined()
  })
})

describe('the content policy', () => {
  it('closes everything the page doesn’t use', () => {
    for (const d of ["default-src 'none'", "script-src 'self'", "connect-src 'none'", "base-uri 'none'", "form-action 'none'"]) expect(CSP).toContain(d)
    expect(CSP).not.toMatch(/unsafe-eval|script-src[^;]*unsafe-inline|\*/)
  })

  it('goes into the built page’s head, after the charset and before any script', () => {
    const html = withMeta('<!doctype html>\n<html>\n  <head>\n    <meta charset="utf-8" />\n    <script src="./boot.js"></script>\n  </head></html>')
    const meta = html.indexOf('http-equiv="Content-Security-Policy"')
    expect(meta).toBeGreaterThan(html.indexOf('charset'))
    expect(meta).toBeLessThan(html.indexOf('<script'))
    expect(html).toContain(`content="${CSP}"`)
    expect(withMeta(html)).toBe(html)
    expect(() => withMeta('<p>no head</p>')).toThrow()
  })

  it('is in the source page the build starts from, so no build can lose it', () => {
    // The build adds it (electron.vite.config.ts); the source page holds no inline script
    // for it to break.
    const source = readFileSync(join(import.meta.dirname, '../renderer/index.html'), 'utf8')
    expect(source).not.toMatch(/<script>(?!<\/script>)/)
    expect(withMeta(source)).toContain(CSP)
  })
})

describe('app://omni', () => {
  const root = mkdtempSync(join(tmpdir(), 'omni-scheme-'))
  mkdirSync(join(root, 'assets'))
  writeFileSync(join(root, 'index.html'), '<!doctype html>')
  writeFileSync(join(root, 'assets', 'a.js'), 'export {}')
  writeFileSync(join(root, '..', `${root.split('/').pop()}-secret.js`), 'secret')
  afterAll(() => {
    rmSync(root, { recursive: true, force: true })
    rmSync(join(root, '..', `${root.split('/').pop()}-secret.js`), { force: true })
  })

  it('is a standard, secure scheme', () => {
    expect(PRIVILEGES).toMatchObject({ standard: true, secure: true })
    expect(PRIVILEGES).not.toHaveProperty('bypassCSP')
  })

  it('serves the renderer’s files and nothing else', () => {
    expect(assetPath(root, `${ORIGIN}/`)).toBe(join(root, 'index.html'))
    expect(assetPath(root, `${ORIGIN}/assets/a.js?x=1#y`)).toBe(join(root, 'assets', 'a.js'))
    // A climb out is folded back in by the URL, or refused: never a file outside root.
    for (const climb of [`${ORIGIN}/../secret.js`, `${ORIGIN}/%2e%2e/secret.js`, `${ORIGIN}/assets/%2e%2e%2f%2e%2e%2fsecret.js`, `${ORIGIN}/assets/..%5c..%5csecret.js`]) {
      const file = assetPath(root, climb)
      expect(file === undefined || file.startsWith(`${root}/`), `${climb} -> ${file}`).toBe(true)
    }
    for (const bad of [`${ORIGIN}/assets/%2e%2e%2f%2e%2e%2fsecret.js`, `${ORIGIN}/a%00.js`, `${ORIGIN}/%E0%A4%A`, 'app://other/index.html', 'file:///etc/passwd', `${ORIGIN}/notes.txt`, `${ORIGIN}/assets`]) {
      expect(assetPath(root, bad), bad).toBeUndefined()
    }
  })

  it('answers every file with the policy, and a type it can’t be sniffed out of', async () => {
    const page = await serveAsset(root, PAGE_URL)
    expect(page.status).toBe(200)
    expect(page.headers.get('content-security-policy')).toBe(CSP)
    expect(page.headers.get('content-type')).toContain('text/html')
    expect(page.headers.get('x-content-type-options')).toBe('nosniff')
    const script = await serveAsset(root, `${ORIGIN}/assets/a.js`)
    expect(script.headers.get('content-type')).toContain('text/javascript')
    expect(await script.text()).toBe('export {}')
    const missing = await serveAsset(root, `${ORIGIN}/assets/gone.js`)
    expect(missing.status).toBe(404)
    expect(missing.headers.get('content-security-policy')).toBe(CSP)
    expect((await serveAsset(root, `${ORIGIN}/../${root.split('/').pop()}-secret.js`)).status).toBe(404)
  })
})
