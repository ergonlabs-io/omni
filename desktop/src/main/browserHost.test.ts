import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'
import { BLINK_OFF, HOST_EXECUTABLE, HOST_SWITCH, hostRules, QUEUE_MAX, SANDBOX, WEB_PREFERENCES, WINDOW } from './browserHostRules'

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

  it('makes a tab’s PDF a download, keeping its name, and leaves everything else', () => {
    const pdf = { 'Content-Type': ['application/pdf; charset=binary'], 'content-disposition': ['inline; filename="map.pdf"'], 'X-Other': ['1'] }
    expect(rules.asFile('mainFrame', pdf)).toEqual({ 'Content-Type': ['application/pdf; charset=binary'], 'X-Other': ['1'], 'Content-Disposition': ['attachment; filename="map.pdf"'] })
    expect(rules.asFile('mainFrame', { 'content-type': ['Application/PDF'] })).toEqual({ 'content-type': ['Application/PDF'], 'Content-Disposition': ['attachment'] })
    expect(rules.asFile('subFrame', pdf)).toBe(pdf)
    const page = { 'content-type': ['text/html'] }
    expect(rules.asFile('mainFrame', page)).toBe(page)
    expect(rules.asFile('mainFrame', undefined)).toBeUndefined()
  })

  it('sandboxes every document without modals, so no page can print', () => {
    expect(SANDBOX).toMatch(/^sandbox /)
    expect(SANDBOX).not.toMatch(/allow-modals/)
    // The site keeps its own origin, scripts and forms.
    for (const flag of ['allow-same-origin', 'allow-scripts', 'allow-forms', 'allow-downloads']) expect(SANDBOX).toContain(flag)
    const site = { 'content-security-policy': ["default-src 'self'"], 'content-type': ['text/html'] }
    for (const kind of ['mainFrame', 'subFrame', 'object'])
      expect(rules.headers(kind, site)).toEqual({ 'content-security-policy': ["default-src 'self'", SANDBOX], 'content-type': ['text/html'] })
    expect(rules.headers('mainFrame', undefined)).toEqual({ 'Content-Security-Policy': [SANDBOX] })
    // A PDF tab is still a download, and sandboxed besides.
    expect(rules.headers('mainFrame', { 'content-type': ['application/pdf'] })).toEqual({ 'content-type': ['application/pdf'], 'Content-Disposition': ['attachment'], 'Content-Security-Policy': [SANDBOX] })
    const script = { 'content-type': ['text/javascript'] }
    expect(rules.headers('script', script)).toBe(script)
    expect(src('browserHost.ts')).toMatch(/onHeadersReceived\(\(d, callback\) => callback\(rules\.refused\(d\.responseHeaders\) \? \{ cancel: true \} : \{ responseHeaders: rules\.headers\(d\.resourceType, d\.responseHeaders\) \}\)\)/)
  })

  it('refuses a Signed HTTP Exchange of any type, and runs without the feature', () => {
    const rules = hostRules({ version: '1' })
    expect(rules.refused({ 'Content-Type': ['application/signed-exchange;v=b3'] })).toBe(true)
    expect(rules.refused({ 'content-type': ['text/html'] })).toBe(false)
    expect(rules.refused({ 'Content-Type': ['text/html, application/signed-exchange;v=b3'] })).toBe(true)
    expect(rules.refused(undefined)).toBe(false)
    expect(rules.featuresOff('A,B')).toBe('A,B,SignedHTTPExchange')
    expect(rules.featuresOff('SignedHTTPExchange')).toBe('SignedHTTPExchange')
    expect(src('browserHost.ts')).toMatch(/appendSwitch\('disable-features', rules\.featuresOff\(/)
  })

  it('turns the file pickers off, keeping what the driver turned off', () => {
    expect(BLINK_OFF).toEqual(['FileSystemAccessLocal'])
    expect(rules.blinkOff('')).toBe('FileSystemAccessLocal')
    expect(rules.blinkOff('AutomationControlled')).toBe('AutomationControlled,FileSystemAccessLocal')
    expect(rules.blinkOff('FileSystemAccessLocal,X')).toBe('FileSystemAccessLocal,X')
    expect(code('browserHost.ts')).toMatch(/appendSwitch\('disable-blink-features', rules\.blinkOff\(app\.commandLine\.getSwitchValue\('disable-blink-features'\)\)\)/)
  })

  it('passes an open of omni that reached it on to the app’s own program', () => {
    expect(rules.relaunch('/Applications/omni.app/Contents/MacOS/omni Browser')).toEqual({ command: '/usr/bin/open', args: ['-n', '/Applications/omni.app'] })
    expect(rules.relaunch('/tmp/x/omni Browser')).toBeNull()
    expect(rules.relaunch('/tmp/Contents/MacOS/omni Browser')).toBeNull()
    const host = code('browserHost.ts')
    for (const event of ['activate', 'open-file', 'open-url']) expect(host).toContain(`app.on('${event}'`)
    // Nothing of the request goes on: only the bundle, opened anew.
    expect(host).toMatch(/spawn\(to\.command, to\.args, \{ detached: true, stdio: 'ignore', env: \{ PATH: '\/usr\/bin:\/bin' \} \}\)/)
    expect(code('index.ts')).toMatch(/requestSingleInstanceLock\(\)[\s\S]*app\.exit\(0\)[\s\S]*second-instance/)
  })

  it('puts notes on the control page as data, never as code, and caps the list', () => {
    const evil = 'https://a.example/"); alert(1); ("'
    const script = rules.push({ url: evil, opener: 3, post: true })
    // The note is JSON inside a JSON string: what the page wrote is a string's contents.
    const line = /q\.push\((".*")\)/.exec(script)![1]!
    expect(JSON.parse(JSON.parse(line))).toEqual({ url: evil, opener: 3, post: true })
    expect(script).toContain(`.length < ${QUEUE_MAX}`)
    expect(rules.note({ url: 'x'.repeat(10000), opener: 1.5, post: false })).toMatchObject({ opener: 1 })
    expect((rules.note({ url: 'x'.repeat(10000), opener: 1, post: false }) as { url: string }).url).toHaveLength(4096)
    // A queue the host fills and only the driver drains: run the script on a stand-in window.
    // A page's windows are capped; the driver's tabs still get through after them.
    const window = {} as { __omniNotes?: string[] }
    const run = (n: Parameters<typeof rules.push>[0]) => new Function('window', `return ${rules.push(n)}`)(window)
    for (let i = 0; i < QUEUE_MAX + 5; i++) run({ url: `https://a.example/${i}`, opener: 1, post: false })
    expect(window.__omniNotes).toHaveLength(QUEUE_MAX)
    run({ tab: 2 })
    expect(window.__omniNotes!.at(-1)).toBe('{"tab":2}')
  })

  it('starts only with the proxy taking everything, loopback included', () => {
    expect(rules.egressReady('http://127.0.0.1:5000', '<-loopback>')).toBe(true)
    expect(rules.egressReady('http://127.0.0.1:5000', 'a.example;<-loopback>')).toBe(true)
    expect(rules.egressReady('', '<-loopback>')).toBe(false)
    expect(rules.egressReady('http://127.0.0.1:5000', '')).toBe(false)
    expect(rules.egressReady('http://127.0.0.1:5000', '<-loopback>x')).toBe(false)
    const host = src('browserHost.ts')
    expect(host).toMatch(/!profile \|\| [^\n]*\|\| !egress\)/)
    expect(host).toContain("appendSwitch('disable-quic')")
    // No download ever asks the person where to save it.
    expect(host).toMatch(/will-download[\s\S]*setSavePath\(join\(profile, 'downloads'/)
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
    expect(entry).toMatch(/!isHost && process\.argv\.some\(\(a\) => a === HOST_SWITCH \|\| a\.startsWith\(`\$\{HOST_SWITCH\}=`\)\)\)[\s\S]*process\.exit\(2\)/)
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
    expect(imports.sort()).toEqual(['./browserHostRules', './browserHostRules', 'electron', 'electron', 'node:child_process', 'node:path'])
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
