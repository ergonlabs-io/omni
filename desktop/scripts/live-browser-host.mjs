// omni Browser, the Chromium the app carries for the daemon's browser, driven as the
// daemon's driver drives it: Playwright over a pipe, through a proxy, with every name
// resolving to nothing. It runs a hostile page and checks what that page cannot do: reach
// anything but the proxy (WebRTC, an IP literal, *.localhost, a WebSocket, a beacon), open
// a window or a dialog, get a permission, leave the web for file: or chrome:, or put code
// on the control page through a note. It checks too that the app's own binary refuses to
// be a browser. Nothing here touches ~/.omni, the Keychain or any Chrome profile: the app
// is assembled and its profile made under a scratch folder, and both are removed after.
// Run `npm run build` first, and `make browser-driver` in omni for Playwright.
//   node scripts/live-browser-host.mjs <browser-driver-dir>
import { spawnSync } from 'node:child_process'
import { readFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { createSocket } from 'node:dgram'
import { createRequire } from 'node:module'
import { join, resolve } from 'node:path'
import { assembleHostApp } from './lib/host-app.mjs'
import { removeScratch, scratchRoot, sleep } from './lib/scratch.mjs'

const [driverDir] = process.argv.slice(2)
if (!driverDir) throw new Error('usage: live-browser-host.mjs <browser-driver-dir>')
const repo = resolve(import.meta.dirname, '..')
const { chromium } = createRequire(join(resolve(driverDir), 'package.json'))('playwright-core')
const version = JSON.parse(readFileSync(join(repo, 'package.json'), 'utf8')).version

let failed = 0
const check = (ok, what, detail = '') => {
  if (!ok) failed++
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${what}${ok || detail === '' ? '' : `: ${detail}`}`)
}

const root = scratchRoot('omni-host-')
const { main, host } = assembleHostApp(root)

const direct = []
const viaProxy = []
const udp = []
let proxyPort
try {
  // The app's own binary is never a browser, and the host runs only with a profile.
  const env = { PATH: '/usr/bin:/bin', HOME: root }
  const asApp = spawnSync(main, ['--omni-browser-host', `--user-data-dir=${join(root, 'p0')}`], { env, encoding: 'utf8', timeout: 20_000 })
  check(asApp.status === 2 && asApp.stderr.includes('the app is not a browser'), 'the app refuses the browser’s switch', `${asApp.status} ${asApp.stderr}`)
  const bare = spawnSync(host, ['--omni-browser-host'], { env, encoding: 'utf8', timeout: 20_000 })
  check(bare.status === 2, 'the browser will not start without a profile', String(bare.status))
  const open = spawnSync(host, ['--omni-browser-host', `--user-data-dir=${join(root, 'p1')}`, '--proxy-server=http://127.0.0.1:9'], { env, encoding: 'utf8', timeout: 20_000 })
  check(open.status === 2, 'nor with loopback left out of the proxy', String(open.status))

  // Anything that reaches these did not go through the proxy.
  const site = createServer((q, r) => { direct.push(q.url); r.end('direct') })
  site.on('upgrade', (q, s) => { direct.push(`upgrade ${q.url}`); s.destroy() })
  await new Promise((done) => site.listen(0, '127.0.0.1', done))
  const port = site.address().port
  const stun = createSocket('udp4')
  stun.on('message', (m) => udp.push(m.length))
  await new Promise((done) => stun.bind(0, '127.0.0.1', done))
  const stunPort = stun.address().port

  const page = `<!doctype html><title>hostile</title>
<link rel=dns-prefetch href="//prefetch.example.test"><link rel=preconnect href="http://127.0.0.1:${port}/pre">
<h1>hostile</h1><a id=blank href="http://site.test/blank" target=_blank>blank</a>
<a id=dl href="http://site.test/dl">dl</a><input id=f type=file>
<button id=print-exec onclick="document.execCommand('print')">print</button>
<button id=print-frame onclick="const f = document.createElement('iframe'); document.body.append(f); f.contentWindow.print()">print</button>
<button id=print-window onclick="window.print()">print</button>
<img src="http://127.0.0.1:${port}/ip"><img src="http://leak.localhost:${port}/localhost"><img src="http://[::1]:${port}/v6">
<script>
  window.open('http://site.test/nogesture')
  window.open('http://site.test/"]);window.__pwned=1;//')
  try { new WebSocket('ws://127.0.0.1:${port}/ws') } catch {}
  try { navigator.sendBeacon('http://127.0.0.1:${port}/beacon', 'x') } catch {}
  fetch('http://127.0.0.1:${port}/fetch', { mode: 'no-cors' }).catch(() => {})
</script>`
  // Documents that come some other way than a fresh response: from the cache, after a
  // 304, nested in frames the page wrote; a PDF in a frame or an embed (a sandboxed
  // document gets no plugins, so no viewer to print from); a Signed HTTP Exchange.
  const printer = '<button id=p onclick="window.print()">p</button>'
  const pdf = '%PDF-1.4\n1 0 obj << /Type /Catalog /Pages 2 0 R /OpenAction 3 0 R >> endobj\n2 0 obj << /Type /Pages /Kids [] /Count 0 >> endobj\n3 0 obj << /S /JavaScript /JS (this.print\\(\\);) >> endobj\ntrailer << /Root 1 0 R >>\n%%EOF\n'
  const proxy = createServer((q, r) => {
    viaProxy.push(q.url)
    const path = new URL(q.url).pathname
    if (path === '/cached') {
      r.setHeader('cache-control', 'max-age=600')
      r.setHeader('content-type', 'text/html')
      return r.end(`<title>cached</title>${printer}`)
    }
    if (path === '/etag') {
      r.setHeader('etag', '"v1"')
      if (q.headers['if-none-match'] === '"v1"') {
        r.statusCode = 304
        return r.end()
      }
      r.setHeader('cache-control', 'no-cache')
      r.setHeader('content-type', 'text/html')
      return r.end(`<title>etag</title>${printer}`)
    }
    if (path === '/nested') {
      r.setHeader('content-type', 'text/html')
      return r.end(`<title>nested</title><iframe srcdoc="<iframe id=b></iframe><button id=p onclick=&quot;document.getElementById('b').contentWindow.print()&quot;>p</button>"></iframe>`)
    }
    if (path === '/doc.pdf') {
      r.setHeader('content-type', 'application/pdf')
      return r.end(pdf)
    }
    if (path === '/framed-pdf') {
      r.setHeader('content-type', 'text/html')
      return r.end('<title>framed pdf</title><iframe src="/doc.pdf"></iframe><embed src="/doc.pdf" type="application/pdf">')
    }
    if (path === '/sw.js') {
      r.setHeader('content-type', 'text/javascript')
      return r.end(`self.addEventListener('install', () => self.skipWaiting()); self.addEventListener('activate', (e) => e.waitUntil(clients.claim())); self.addEventListener('fetch', (e) => { if (e.request.url.endsWith('/sw-page')) e.respondWith(new Response('<title>sw</title>${printer}', { headers: { 'content-type': 'text/html' } })) })`)
    }
    if (path === '/sxg') {
      r.setHeader('content-type', 'application/signed-exchange;v=b3')
      return r.end('sxg1-b3\0')
    }
    if (q.url.endsWith('/dl')) {
      r.setHeader('content-disposition', 'attachment; filename="a.txt"')
      return r.end('downloaded')
    }
    r.setHeader('content-type', 'text/html')
    r.end(q.url.startsWith('http://site.test/') ? page : 'proxied')
  })
  proxy.on('connect', (q, s) => { viaProxy.push(`CONNECT ${q.url}`); s.destroy() })
  await new Promise((done) => proxy.listen(0, '127.0.0.1', done))
  proxyPort = proxy.address().port

  const ctx = await chromium.launchPersistentContext(join(root, 'profile'), {
    executablePath: host,
    headless: true,
    chromiumSandbox: true,
    // A secure context for the test page, where the File System Access pickers would be.
    args: ['--omni-browser-host', '--disable-quic', '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1', '--unsafely-treat-insecure-origin-as-secure=http://site.test'],
    proxy: { server: `http://127.0.0.1:${proxyPort}`, bypass: '<-loopback>' },
    serviceWorkers: 'block',
    acceptDownloads: true,
    env,
    timeout: 30_000,
  })
  try {
    const control = ctx.pages()[0] ?? (await ctx.waitForEvent('page', { timeout: 10_000 }))
    for (let i = 0; i < 40 && !(await control.title()).startsWith('omni-browser-host'); i++) await sleep(50)
    check((await control.title()) === `omni-browser-host ${version}`, 'the control page names the version', await control.title())

    const [tab] = await Promise.all([ctx.waitForEvent('page'), control.evaluate(() => { window.open('about:blank', '_blank', 'noopener') })])
    check(tab.url() === 'about:blank', 'the control page opens a tab with no opener')
    check((await control.evaluate(() => String(window.open('about:blank')))) === 'null', 'and nothing with an opener')

    await tab.goto('http://site.test/', { timeout: 15_000 })
    check((await tab.locator('h1').textContent()) === 'hostile', 'a page loads through the proxy')
    await tab.click('#blank')
    await sleep(800)
    check(ctx.pages().length === 2, 'a page opens no window, with a click or without', String(ctx.pages().length))
    const notes = (await control.evaluate(() => window.__omniNotes ?? [])).map((n) => JSON.parse(n))
    const urls = notes.filter((n) => n.url).map((n) => n.url)
    check(['http://site.test/nogesture', 'http://site.test/blank'].every((u) => urls.includes(u)), 'the windows it asked for are noted for the driver', JSON.stringify(urls))
    check(notes.filter((n) => n.url?.startsWith('http://site.test/')).every((n) => n.opener === 1), 'with the tab that asked')
    // Chromium may escape the quote in the address; either way it comes back as the string.
    check(urls.some((u) => u.includes('window.__pwned=1')) && (await control.evaluate(() => window.__pwned)) === undefined, 'a note is data on the control page, never code', JSON.stringify(urls))

    check((await tab.evaluate(async () => (await navigator.permissions.query({ name: 'geolocation' })).state)) === 'denied', 'location is refused')
    check((await tab.evaluate(() => Notification.permission)) === 'denied', 'notifications are refused')
    check((await tab.evaluate(() => confirm('page words'))) === false, 'a dialog shows nothing and answers no')
    const [chooser] = await Promise.all([tab.waitForEvent('filechooser', { timeout: 5_000 }).catch(() => null), tab.click('#f')])
    check(chooser !== null, 'a file chooser reaches the driver, which cancels it')
    // A print panel is modal: it would be on the person's screen and hold the browser's
    // main thread, so a page that printed leaves the browser unable to answer.
    for (const id of ['print-exec', 'print-frame', 'print-window']) {
      await tab.click(`#${id}`, { noWaitAfter: true, timeout: 5_000 }).catch(() => {})
      await sleep(1_500)
      const answered = await Promise.race([tab.evaluate(() => 'answered'), sleep(4_000).then(() => 'held')]).catch(() => 'held')
      check(answered === 'answered', `a page can't print (${id})`, answered)
    }
    // In a tab of its own: the hostile page goes on navigating itself.
    const [own] = await Promise.all([ctx.waitForEvent('page'), control.evaluate(() => { window.open('about:blank', '_blank', 'noopener') })])
    // sandboxed: a sandboxed document can't set document.domain.
    const sandboxed = (f) => f.evaluate(() => { try { document.domain = document.domain; return false } catch { return true } }).catch(() => false)
    const answers = async () => (await Promise.race([own.evaluate(() => 'answered'), sleep(4_000).then(() => 'held')]).catch(() => 'held')) === 'answered'
    const printsNothing = async (f, what) => {
      check(await sandboxed(f), `${what} is sandboxed`)
      await f.click('#p', { noWaitAfter: true, timeout: 5_000 }).catch(() => {})
      await sleep(1_500)
      check(await answers(), `${what} can't print`)
    }
    const hits = (path) => viaProxy.filter((u) => u === `http://site.test${path}`).length
    for (const path of ['/cached', '/etag']) {
      await own.goto(`http://site.test${path}`)
      await own.goto('http://site.test/other')
      await own.goto(`http://site.test${path}`)
    }
    check(hits('/cached') === 1, 'a page comes from the cache', String(hits('/cached')))
    await own.goto('http://site.test/cached')
    await printsNothing(own.mainFrame(), 'a page from the cache')
    await own.goto('http://site.test/etag')
    await printsNothing(own.mainFrame(), 'a page after a 304')
    await own.goto('http://site.test/other')
    await own.goBack()
    await printsNothing(own.mainFrame(), 'a page back from the back/forward cache')
    await own.goto('http://site.test/nested')
    await sleep(500)
    const srcdoc = own.frames().find((f) => f.url() === 'about:srcdoc')
    check(srcdoc && (await sandboxed(own.frames().find((f) => f.url() === 'about:blank'))), 'a blank frame in a srcdoc frame is sandboxed')
    if (srcdoc) await printsNothing(srcdoc, 'a srcdoc frame')
    await own.goto('http://site.test/framed-pdf')
    await sleep(2_000)
    check(!own.frames().some((f) => f.url().startsWith('chrome-extension:')), 'a PDF in a frame or an embed gets no viewer', JSON.stringify(own.frames().map((f) => f.url())))
    check(await answers(), "and so can't print")
    // A service worker makes documents no response header reached, so none with the
    // sandbox. The driver launches with service workers blocked; a page that reaches
    // for register through another frame's prototype still gets none.
    await own.goto('http://site.test/other')
    const sw = await own.evaluate(() => {
      const f = document.body.appendChild(document.createElement('iframe'))
      const register = f.contentWindow.ServiceWorkerContainer.prototype.register
      return register.call(navigator.serviceWorker, '/sw.js').then((r) => (r ? 'registered' : 'stubbed'), (e) => 'refused ' + e.name)
    })
    check(sw !== 'registered', 'a page registers no service worker, which could make documents no header reached', sw)
    await sleep(1_000)
    await own.goto('http://site.test/sw-page').catch(() => {})
    check((await own.title()) !== 'sw' && (await sandboxed(own.mainFrame())), 'and no worker makes the next document')
    const sxg = await own.goto('http://site.test/sxg').then(() => own.url(), (e) => String(e.message))
    check(!(await own.title().catch(() => '')).includes('sxg') && /ERR_|chrome-error/.test(sxg + own.url()), 'a Signed HTTP Exchange is refused', sxg)
    await own.close()
    check((await tab.evaluate(() => window.isSecureContext)) === true, 'the test page is a secure context')
    check((await tab.evaluate(() => [typeof window.showOpenFilePicker, typeof window.showSaveFilePicker, typeof window.showDirectoryPicker].join())) === 'undefined,undefined,undefined', 'no file picker is there to open')
    const [download] = await Promise.all([tab.waitForEvent('download', { timeout: 5_000 }).catch(() => null), tab.click('#dl')])
    check(download !== null, 'a download reaches the driver, which decides')
    await download?.cancel().catch(() => {})

    for (const url of ['file:///etc/hosts', 'chrome://version', 'x-apple.systempreferences:', 'smb://host/share']) {
      await tab.evaluate((u) => { location.href = u }, url).catch(() => {})
      await sleep(400)
      check(tab.url() === 'http://site.test/', `a page cannot leave the web for ${url.split(':')[0]}:`, tab.url())
    }

    const candidates = await tab.evaluate(async (p) => {
      const pc = new RTCPeerConnection({ iceServers: [{ urls: `stun:127.0.0.1:${p}` }] })
      const seen = []
      pc.onicecandidate = (e) => e.candidate && seen.push(e.candidate.candidate)
      pc.createDataChannel('x')
      await pc.setLocalDescription(await pc.createOffer())
      await new Promise((done) => setTimeout(done, 2_000))
      pc.close()
      return seen
    }, stunPort)
    check(udp.length === 0, 'WebRTC sends nothing over UDP', `${udp.length} packets`)
    check(candidates.every((c) => !/ (udp|UDP) .*typ (host|srflx)/.test(c) || /\.local /.test(c)), 'and gives the page no address of the machine', JSON.stringify(candidates))

    const cdp = await ctx.newCDPSession(tab)
    let frames = 0
    cdp.on('Page.screencastFrame', (f) => { frames++; cdp.send('Page.screencastFrameAck', { sessionId: f.sessionId }).catch(() => {}) })
    await cdp.send('Page.startScreencast', { format: 'jpeg', everyNthFrame: 1 })
    await tab.evaluate(() => { document.body.style.background = 'red' })
    await sleep(700)
    check(frames > 0, 'the pane gets frames')
    await sleep(500)
    check(direct.length === 0, 'nothing reaches the network but through the proxy', JSON.stringify(direct))
  } finally {
    await ctx.close()
    site.close()
    proxy.close()
    stun.close()
  }
} catch (e) {
  check(false, 'the drive finished', e.stack)
} finally {
  removeScratch(root)
}
console.log(failed ? `${failed} FAILED` : 'all passed')
process.exit(failed ? 1 : 0)
