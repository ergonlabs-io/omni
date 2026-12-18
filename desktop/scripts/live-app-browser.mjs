// omni Browser from the packaged app: the dmg installed into a scratch folder, its own
// daemon on a scratch home, and a scripted model on loopback that browses. The shipped
// browser is at the public-sites level, where the egress proxy refuses loopback, so the
// page is a public one with no sign-in (example.com), and a mock site on loopback is
// the page it must not reach. It checks that the daemon started the app's browser, as
// the driver starts it, behind the proxy and signed out, and that the pane shows its
// frames. A yes goes through `omni approve` under script(1), as live-browser-agent.mjs.
// Run `npm run package` first.
//   node scripts/live-app-browser.mjs <out-dir>
import { execFileSync, spawn } from 'node:child_process'
import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { join } from 'node:path'
import { App, builtDmg, install } from './lib/app.mjs'
import { fakeModel } from './lib/fake-model.mjs'
import { cleanEnv, connect, pidsOf, removeScratch, scratchHome, scratchRoot, serve, sleep, until } from './lib/scratch.mjs'

const [out] = process.argv.slice(2)
if (!out) throw new Error('usage: live-app-browser.mjs <out-dir>')
mkdirSync(out, { recursive: true })
const PUBLIC = 'https://example.com/'

const root = scratchRoot('omni-appbrowser-')
const model = await fakeModel({ reply: 'Done.' })
const home = scratchHome(root, model.url)
const appPath = install(builtDmg(), root)
const exe = join(appPath, 'Contents/Resources/bin/omni')
const host = join(appPath, 'Contents/MacOS/omni Browser')
const project = join(root, 'work')
mkdirSync(project)

// The page the browser must not reach: a mock site on loopback.
let mockHits = 0
const mock = createServer((_req, res) => {
  mockHits++
  res.end('<title>Mock</title><p>MOCK-SITE</p>')
})
await new Promise((done) => mock.listen(0, '127.0.0.1', done))
const MOCK = `http://127.0.0.1:${mock.address().port}/`

const inTerminal = (argv) =>
  new Promise((done, fail) => {
    const p = spawn('/usr/bin/script', ['-q', '/dev/null', ...argv], { env: cleanEnv(home), stdio: ['ignore', 'pipe', 'pipe'] })
    let said = ''
    p.stdout.on('data', (d) => (said += d))
    p.stderr.on('data', (d) => (said += d))
    p.on('exit', (code) => (code === 0 ? done(said) : fail(new Error(`${argv.join(' ')}: ${code}: ${said}`))))
  })

const checks = []
const check = (name, ok, detail = '') => {
  checks.push({ name, ok: !!ok })
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${name}${detail ? `: ${detail}` : ''}`)
}
const browse = (tool, args) => ({ name: 'mcp', input: { server: 'omni.browser', tool, arguments: args, justification: 'checking the page' } })

const daemon = serve(exe, home)
let app
let approving = true
try {
  const c = await until('the daemon', async () => {
    try {
      return await connect(home)
    } catch {
      return undefined
    }
  }, 60_000)
  // The daemon unpacks the bundles the app carries as it starts: the browser can't
  // start before they are in.
  const unpacked = (kind, file) => {
    const dir = join(home, 'servers', kind)
    return existsSync(dir) && readdirSync(dir).some((d) => existsSync(join(dir, d, file)))
  }
  await until('the bundles to be unpacked', () => unpacked('node-runtime', 'bin/node') && unpacked('browser-driver', 'MANIFEST'), 120_000)
  const status = await c.call('daemon.status', {})
  check('status says the browser is the app’s own', status.browserSetup?.chrome === 'app', JSON.stringify(status.browserSetup))
  const { session } = await c.call('session.create', { clientMsgId: 'a1', path: project, name: 'app-browser' })

  // Whatever the session asks, yes, from a terminal, as a person would give it.
  const asked = []
  void (async () => {
    while (approving) {
      const list = (await c.call('approval.list', { sessionId: session.id }).catch(() => ({}))).approvals ?? []
      for (const p of list) {
        asked.push(p.request.title)
        await inTerminal([exe, 'approve', p.request.approvalId, '--session', session.id]).catch(() => {})
      }
      await sleep(300)
    }
  })()
  const idle = () => until('the turn to end', async () => (await c.call('session.get', { sessionId: session.id })).session.state !== 'running', 90_000)

  model.script.push({ tool: browse('browser_navigate', { url: PUBLIC }) }, { tool: browse('browser_read', {}) })
  await c.call('session.submit', { sessionId: session.id, clientMsgId: 'u1', input: { content: [{ type: 'text', text: 'What does example.com say?' }] } })
  await until('the read to reach the model', async () => model.requests.some((b) => b.includes('Example Domain')), 90_000)
  check('the agent read the public page', true)

  // The browser that read it: omni Browser, from this app, as the driver starts it.
  const lines = pidsOf('omni Browser --').map((pid) => execFileSync('ps', ['-ww', '-o', 'command=', '-p', String(pid)]).toString().trim())
  // The driver's own command line names the host too: the browser is the line that starts with it.
  const main = lines.find((l) => l.startsWith(`${host} `) && !l.includes(' --type='))
  check('the browser is the app’s omni Browser', main?.startsWith(`${host} `), main?.slice(0, 160))
  check('it runs as the host, headless', main?.includes(' --omni-browser-host ') && main?.includes(' --headless'))
  check('it goes only through the daemon’s proxy', /--proxy-server=http:\/\/127\.0\.0\.1:\d+ /.test(main ?? '') && main?.includes('--proxy-bypass-list=<-loopback>'))
  check('it resolves no name itself', main?.includes('--host-resolver-rules=MAP * ~NOTFOUND'))
  check('its profile is in the scratch home', main?.includes(`--user-data-dir=${home}/`))
  check('no Chrome for Testing was started', pidsOf('Google Chrome for Testing').length === 0)
  const markers = execFileSync('find', [home, '-name', 'omni-key.json']).toString().trim().split('\n').filter(Boolean)
  const marker = markers.map((m) => readFileSync(m, 'utf8')).find((m) => m.includes('"app"'))
  check('the profile is marked signed out, in the app’s browser', marker && JSON.parse(marker).store === 'signed_out', marker)
  await idle()

  // The mock site on loopback is refused, and never reached.
  model.script.push({ tool: browse('browser_navigate', { url: MOCK }) })
  const before = model.requests.length
  await c.call('session.submit', { sessionId: session.id, clientMsgId: 'u2', input: { content: [{ type: 'text', text: 'Now the local page.' }] } })
  await until('the answer to the step', async () => model.requests.length > before + 1, 60_000)
  await idle()
  const said = model.requests.at(-1)
  check('loopback is refused', !said.includes('MOCK-SITE') && mockHits === 0, said.slice(said.lastIndexOf('tool_result'), said.lastIndexOf('tool_result') + 300))

  // The pane shows the app's browser.
  app = new App(appPath, home, join(root, 'user'))
  const win = await app.open()
  await win.waitFor('app-browser', 30_000)
  await win.eval(`[...document.querySelectorAll('.sidebar button, .sidebar a, .row')].find((b) => b.innerText.includes('app-browser'))?.click()`)
  await sleep(500)
  await win.eval(`document.querySelector('[aria-label="Show or hide the browser"]')?.click()`)
  const frames = await until('frames in the pane', async () => Number(await win.eval(`document.querySelector('.browser-frame')?.dataset.frames ?? 0`)) || undefined, 30_000).catch(() => 0)
  check('the pane shows the page', frames > 0, `frames ${frames}`)
  writeFileSync(join(out, 'pane.png'), await win.screenshot())
  console.log(`asked: ${asked.length}: ${asked.join(' | ')}`)
} catch (e) {
  check('the drive ran to the end', false, String(e?.stack ?? e))
  const last = model.requests.at(-1) ?? ''
  console.log(`model requests: ${model.requests.length}; the last ends: ${last.slice(-1500)}`)
} finally {
  approving = false
  await app?.quit().catch(() => {})
  daemon.kill('SIGTERM')
  await until('the daemon to stop', () => daemon.exitCode !== null || daemon.signalCode !== null, 30_000).catch(() => {})
  await sleep(500)
  check('no omni Browser is left', pidsOf(host).length === 0)
  mock.close()
  await model.close()
  removeScratch(root)
}
const failed = checks.filter((x) => !x.ok).length
console.log(failed ? `${failed} failed` : 'all passed')
process.exit(failed ? 1 : 0)
