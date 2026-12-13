// The browser pane in the built app, in real Electron, against a daemon on a
// scratch home, its own headless Chrome, a fake model on loopback and the mock app in
// scripts/mock-app on loopback. It previews the app from the empty pane, measures
// the frame rate and how long a click takes to show while the person has control, checks
// that a typed password is nowhere in the omni home, and adds a line to
// docs/measurements.jsonl. Run `npm run build` first, and `make browser-driver` in omni.
//   node scripts/live-browser.mjs <omni-binary> <browser-driver-dir> <out-dir>
import { execFileSync, spawn } from 'node:child_process'
import { appendFileSync, cpSync, mkdirSync, readdirSync, readFileSync, statSync, writeFileSync } from 'node:fs'
import { arch, totalmem } from 'node:os'
import { join, resolve } from 'node:path'
import { fakeModel } from './lib/fake-model.mjs'
import { openApp, putOnPath } from './lib/live.mjs'
import { connect, removeScratch, scratchHome, scratchRoot, serve, sleep, until } from './lib/scratch.mjs'

const [exe, driverDir, out] = process.argv.slice(2)
if (!exe || !driverDir || !out) throw new Error('usage: live-browser.mjs <omni-binary> <browser-driver-dir> <out-dir>')
mkdirSync(out, { recursive: true })
const repo = resolve(import.meta.dirname, '..')
const PORT = 5281
const SECRET = 'pane-typed-secret-6602'

const root = scratchRoot('omni-br31-')
const model = await fakeModel({ reply: 'Done.' })
const home = scratchHome(root, model.url)
writeFileSync(join(home, 'omni.conf'), readFileSync(join(home, 'omni.conf'), 'utf8').replace('[native]\n', '[native]\nfirst_party_servers = ["omni.browser"]\n'))
// The pinned bundle, where the daemon looks for it.
const manifest = execFileSync('/usr/bin/shasum', ['-a', '256', join(driverDir, 'MANIFEST')]).toString().split(' ')[0]
cpSync(driverDir, join(home, 'servers', 'browser-driver', manifest.slice(0, 16)), { recursive: true })
const project = join(root, 'work')
mkdirSync(project)
const agents = join(root, 'agents')
mkdirSync(agents)
putOnPath(agents, exe)

// The mock app runs from the project's folder, so the daemon offers it to preview.
const site = spawn(process.execPath, [join(repo, 'scripts/mock-app/serve.mjs'), String(PORT)], { cwd: project, stdio: 'ignore' })
const daemon = serve(exe, home)
let app
const result = { at: new Date().toISOString(), kind: 'browser-pane', commit: execFileSync('git', ['rev-parse', '--short', 'HEAD'], { cwd: repo }).toString().trim(), arch: arch(), memGB: Math.round(totalmem() / 2 ** 30) }
try {
  const c = await until('the daemon', async () => {
    try {
      return await connect(home)
    } catch {
      return undefined
    }
  }, 20_000)
  await c.call('session.create', { clientMsgId: 'br31-1', path: project, name: 'preview-app' })
  c.close()

  app = await openApp({ root, home, out })
  await app.send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 2, mobile: false })
  await app.waitFor('preview-app', 20_000)
  await app.evalJs(`[...document.querySelectorAll('.sidebar button, .sidebar a, .row')].find((b) => b.innerText.includes('preview-app'))?.click()`)
  await sleep(500)
  await app.evalJs(`document.querySelector('[aria-label="Show or hide the browser"]').click()`)
  await app.waitFor('Preview your app', 20_000)
  await app.shot('live-browser-empty')

  const opened = Date.now()
  await app.click(`Preview your applocalhost:${PORT}`).catch(() => app.evalJs(`document.querySelector('.browser-preview .btn').click()`))
  const frames = () => app.evalJs(`Number(document.querySelector('.browser-frame')?.dataset.frames ?? 0)`)
  await until('the first frame', async () => (await frames()) > 0, 30_000)
  result.firstFrameMs = Date.now() - opened
  await sleep(1500)
  await app.shot('live-browser-preview')

  // Frame rate, on a page that moves every frame.
  const go = async (path) => {
    await app.evalJs(`document.querySelector('#browser-address').focus()`)
    await sleep(100) // the field selects what's there once it has focus
    await app.send('Input.insertText', { text: `localhost:${PORT}${path}` })
    await app.press('Enter')
    const want = `http://localhost:${PORT}${path === '/' ? '' : path}`
    const shown = () => app.evalJs(`document.querySelector('.browser-address-shown')?.innerText.replace(/\\s/g, '') ?? document.querySelector('.browser-note')?.innerText ?? '(editing)'`)
    await until(`the address ${path}`, async () => (await shown()) === want, 15_000).catch(async (e) => {
      throw new Error(`${e.message}: the pane shows ${JSON.stringify(await shown())}`)
    })
  }
  await go('/anim')
  await sleep(1500)
  const f0 = await frames()
  const t0 = Date.now()
  await sleep(5000)
  result.fps = Math.round(((await frames()) - f0) / ((Date.now() - t0) / 1000))

  // Click to the frame that shows it, while the person has control.
  await go('/')
  await sleep(800)
  await app.click('Take over')
  await app.waitFor('You have control', 10_000)
  const box = await app.evalJs(`(() => { const r = document.querySelector('.browser-frame').getBoundingClientRect(); return { x: r.x + r.width / 2, y: r.y + r.height * 0.8 } })()`)
  const lags = []
  for (let i = 0; i < 20; i++) {
    await sleep(400)
    const before = await frames()
    const start = Date.now()
    await app.send('Input.dispatchMouseEvent', { type: 'mousePressed', x: box.x, y: box.y, button: 'left', clickCount: 1 })
    await app.send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: box.x, y: box.y, button: 'left', clickCount: 1 })
    await until('a frame after the click', async () => (await frames()) > before, 5000)
    lags.push(Date.now() - start)
  }
  lags.sort((a, b) => a - b)
  const at = (q) => lags[Math.min(lags.length - 1, Math.floor(q * lags.length))]
  result.clickToFrameMs = { n: lags.length, p50: at(0.5), p95: at(0.95), max: lags.at(-1) }
  await app.shot('live-browser-takeover')

  // A password typed into the page, through the pane, ends up nowhere omni keeps.
  await app.click('Done')
  await until('the hand-back', async () => !(await app.evalJs(`document.querySelector('#browser-address').disabled`)), 10_000)
  await go('/signin')
  await sleep(500)
  await app.click('Take over')
  await app.waitFor('You have control', 10_000)
  await app.evalJs(`document.querySelector('.browser-screen').focus()`)
  for (const ch of SECRET) await app.press(ch)
  await sleep(300)
  await app.shot('live-browser-typing')
  await app.press('Enter')
  await sleep(1000)
  await app.click('Done')
  const found = []
  const walk = (dir) => {
    for (const name of readdirSync(dir)) {
      const p = join(dir, name)
      const st = statSync(p, { throwIfNoEntry: false })
      if (!st) continue
      if (st.isDirectory()) {
        // The browser's own profile is Chrome's to keep, as any browser keeps form data.
        if (!p.includes(join('home', 'browser'))) walk(p)
      } else if (st.isFile() && st.size < 64 << 20 && readFileSync(p).includes(SECRET)) found.push(p)
    }
  }
  walk(home)
  result.secretFoundIn = found.map((p) => p.slice(home.length))
  if (found.length) throw new Error(`the typed password is in ${found.join(', ')}`)
  if (app.problems.length) console.error('page problems:', [...new Set(app.problems)].join('\n'))
  appendFileSync(join(repo, 'docs/measurements.jsonl'), `${JSON.stringify(result)}\n`)
  console.log(JSON.stringify(result))
} finally {
  app?.close()
  daemon.kill()
  site.kill()
  model.close?.()
  await sleep(1500)
  removeScratch(root)
}
