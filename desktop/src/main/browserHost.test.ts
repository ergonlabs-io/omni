import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'
import { HOST_EXECUTABLE, HOST_SWITCH, hostRules, QUEUE_MAX, WEB_PREFERENCES, WINDOW } from './browserHostRules'

const rules = hostRules({ version: '1.2.3' })
const src = (name: string) => readFileSync(join(__dirname, name), 'utf8')
// code is a file without its comments, which name what the code must not do.
const code = (name: string) => src(name).replace(/^\s*\/\/.*$/gm, '')

describe('omni Browser, the app’s Chromium for the daemon’s browser', () => {
  it('gives pages Chromium’s sandbox and nothing of Node or the app', () => {
    expect(WEB_PREFERENCES).toMatchObject({
      sandbox: true,
      contextIsolation: true,
      nodeIntegration: false,
      nodeIntegrationInSubFrames: false,
      nodeIntegrationInWorker: false,
      webviewTag: false,
      webSecurity: true,
      allowRunningInsecureContent: false,
      disableDialogs: true,
    })
    expect(WEB_PREFERENCES).not.toHaveProperty('preload')
    expect(WINDOW).toMatchObject({ show: false, focusable: false })
  })

  it('opens a window only for the control page: an empty one with no opener', () => {
    expect(rules.mayOpen(true, 'about:blank', 'noopener')).toBe(true)
    expect(rules.mayOpen(true, 'about:blank', 'width=10, noopener')).toBe(true)
    expect(rules.mayOpen(true, 'about:blank', '')).toBe(false)
    expect(rules.mayOpen(true, 'https://example.com/', 'noopener')).toBe(false)
    expect(rules.mayOpen(false, 'about:blank', 'noopener')).toBe(false)
    expect(rules.mayOpen(false, 'https://example.com/', '')).toBe(false)
  })

  it('keeps the control page on about:blank and pages on the web', () => {
    expect(rules.mayNavigate('https://example.com/', true, true)).toBe(false)
    expect(rules.mayNavigate('about:blank', true, true)).toBe(false)
    expect(rules.mayNavigate('https://example.com/a', true, false)).toBe(true)
    expect(rules.mayNavigate('http://example.com/a', true, false)).toBe(true)
    expect(rules.mayNavigate('about:blank', true, false)).toBe(true)
    for (const url of ['file:///etc/hosts', 'chrome://settings', 'mailto:a@b.example', 'smb://host/share', 'x-apple.systempreferences:', 'javascript:1', 'data:text/html,hi', 'blob:https://a.example/1', 'not a url'])
      expect(rules.mayNavigate(url, true, false), url).toBe(false)
    expect(rules.mayNavigate('data:text/html,hi', false, false)).toBe(true)
    expect(rules.mayNavigate('about:srcdoc', false, false)).toBe(true)
    expect(rules.mayNavigate('file:///etc/hosts', false, false)).toBe(false)
  })

  it('puts notes on the control page as data, never as code, and caps the list', () => {
    const evil = 'https://a.example/"); alert(1); ("'
    const script = rules.push({ url: evil, opener: 3, post: true })
    // The note is JSON inside a JSON string: what the page wrote is a string's contents.
    const line = /q\.push\((".*")\)/.exec(script)![1]!
    expect(JSON.parse(JSON.parse(line))).toEqual({ url: evil, opener: 3, post: true })
    expect(script).toContain(`q.length < ${QUEUE_MAX}`)
    expect(rules.note({ url: 'x'.repeat(10000), opener: 1.5, post: false })).toMatchObject({ opener: 1 })
    expect((rules.note({ url: 'x'.repeat(10000), opener: 1, post: false }) as { url: string }).url).toHaveLength(4096)
    // A queue the host fills and only the driver drains: run the script on a stand-in window.
    const window = {} as { __omniNotes?: string[] }
    for (let i = 0; i < QUEUE_MAX + 5; i++) new Function('window', `return ${rules.push({ tab: i })}`)(window)
    expect(window.__omniNotes).toHaveLength(QUEUE_MAX)
  })

  it('names its version on the control page, for the driver to check', () => {
    expect(rules.controlTitle).toBe('omni-browser-host 1.2.3')
  })

  it('is chosen by its executable, and the app refuses the browser’s switch', () => {
    const entry = src('entry.ts')
    // entry.ts writes these out rather than importing them, so the bundles stay apart.
    expect(entry).toContain(`const HOST_EXECUTABLE = '${HOST_EXECUTABLE}'`)
    expect(entry).toContain(`const HOST_SWITCH = '${HOST_SWITCH}'`)
    expect(entry).toMatch(/basename\(process\.execPath\) === HOST_EXECUTABLE/)
    expect(entry).toMatch(/!isHost && process\.argv\.includes\(HOST_SWITCH\)[\s\S]*process\.exit\(2\)/)
    expect(entry).not.toMatch(/^import .* from '\.\//m)
  })

  it('has one name in the packaging, here and in the daemon that looks for it', () => {
    const root = join(__dirname, '../../..')
    expect(require(join(root, 'desktop/scripts/lib/browser-host.cjs')).HOST_EXECUTABLE).toBe(HOST_EXECUTABLE)
    expect(readFileSync(join(root, 'internal/appsig/appsig.go'), 'utf8')).toContain(`const BrowserHost = "${HOST_EXECUTABLE}"`)
  })

  it('loads nothing of the app: no daemon client, preload, window or approvals', () => {
    const host = code('browserHost.ts')
    const imports = [...host.matchAll(/^import .* from '([^']+)'/gm)].map((m) => m[1])
    expect(imports.sort()).toEqual(['./browserHostRules', './browserHostRules', 'electron', 'electron'])
    expect(src('browserHostRules.ts')).not.toMatch(/^import (?!type )/m)
    expect(host).not.toMatch(/ipcMain|preload|safeStorage|setAsDefaultProtocolClient|registerSchemesAsPrivileged|autoUpdater|crashReporter\.start|openExternal/)
  })

  it('refuses every permission a page asks for, and answers no proxy login', () => {
    const host = src('browserHost.ts')
    expect(host).toMatch(/setPermissionRequestHandler\(\(_wc, _permission, callback\) => callback\(false\)\)/)
    expect(host).toMatch(/setPermissionCheckHandler\(\(\) => false\)/)
    expect(host).toMatch(/setDevicePermissionHandler\(\(\) => false\)/)
    expect(host).toMatch(/setWebRTCIPHandlingPolicy\(rules\.webrtcPolicy\)/)
    expect(rules.webrtcPolicy).toBe('disable_non_proxied_udp')
    expect(host).toMatch(/app\.enableSandbox\(\)/)
    expect(host).not.toMatch(/app\.on\('login'/)
  })
})
