// A tainted session browsing with the browser as tools of its own: the built app in
// real Electron, a daemon on a scratch home, its own headless Chrome, two mock apps on
// loopback and a scripted model on loopback (no real site, account or model). It
// checks that the pane opens by itself, that each step's row reads what it did, that a
// site the person named is asked about once, for the task, and that its front page
// asks no more after a yes. Every yes goes through `omni approve` under script(1),
// which gives it a terminal of its own, as a person's would. Run `npm run build`
// first, and `make browser-driver` in omni. A bench build of omni (-tags omnibench) with
// OMNI_BENCH_BROWSER=loopback:5284 keeps the browser at the mock level, with no keys.
//   node scripts/live-browser-grants.mjs <omni-binary> <browser-driver-dir> <out-dir>
import { execFileSync, spawn } from 'node:child_process'
import { cpSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs'
import { join, resolve } from 'node:path'
import { fakeModel } from './lib/fake-model.mjs'
import { openApp, putOnPath } from './lib/live.mjs'
import { cleanEnv, connect, removeScratch, scratchHome, scratchRoot, serve, sleep, until } from './lib/scratch.mjs'

const [exe, driverDir, out] = process.argv.slice(2)
if (!exe || !driverDir || !out) throw new Error('usage: live-browser-grants.mjs <omni-binary> <browser-driver-dir> <out-dir>')
mkdirSync(out, { recursive: true })
const repo = resolve(import.meta.dirname, '..')
const PORT = 5284
const APP = `http://localhost:${PORT}`
// The same app at another origin: one port, as a bench build's browser is held to one.
const OTHER = `http://127.0.0.1:${PORT}`
const inTerminal = (argv) =>
  new Promise((done, fail) => {
    const p = spawn('/usr/bin/script', ['-q', '/dev/null', ...argv], { env: cleanEnv(home), stdio: ['ignore', 'pipe', 'pipe'] })
    let said = ''
    p.stdout.on('data', (d) => (said += d))
    p.stderr.on('data', (d) => (said += d))
    p.on('exit', (code) => (code === 0 ? done(said) : fail(new Error(`${argv.join(' ')}: ${code}: ${said}`))))
  })

const root = scratchRoot('omni-grants-')
const model = await fakeModel({ reply: 'Done.' })
const home = scratchHome(root, model.url)
writeFileSync(join(home, 'omni.conf'), readFileSync(join(home, 'omni.conf'), 'utf8').replace('[native]\n', '[native]\nfirst_party_servers = ["omni.browser"]\n'))
const manifest = execFileSync('/usr/bin/shasum', ['-a', '256', join(driverDir, 'MANIFEST')]).toString().split(' ')[0]
cpSync(driverDir, join(home, 'servers', 'browser-driver', manifest.slice(0, 16)), { recursive: true })
// The driver runs on the Node runtime the build leaves beside it, installed the same way.
const runtimeDir = join(driverDir, '..', 'node-runtime', 'darwin-arm64')
const runtime = execFileSync('/usr/bin/shasum', ['-a', '256', join(runtimeDir, 'MANIFEST')]).toString().split(' ')[0]
cpSync(runtimeDir, join(home, 'servers', 'node-runtime', runtime.slice(0, 16)), { recursive: true })
const project = join(root, 'work')
mkdirSync(project)
const agents = join(root, 'agents')
mkdirSync(agents)
putOnPath(agents, exe)

const sites = [PORT].map((port) => spawn(process.execPath, [join(repo, 'scripts/mock-app/serve.mjs'), String(port)], { cwd: project, stdio: 'ignore' }))
const daemon = serve(exe, home)
const step = (name, input) => ({ name, input })

const checks = []
const check = (name, ok, detail = '') => {
  checks.push({ name, ok: !!ok, detail })
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${name}${detail ? `: ${detail}` : ''}`)
}

let app
let c
let approving = true
try {
  c = await until('the daemon', async () => {
    try {
      return await connect(home)
    } catch {
      return undefined
    }
  }, 20_000)
  const { session } = await c.call('session.create', { clientMsgId: 'g1', path: project, name: 'museum-hours' })
  app = await openApp({ root, home, out })
  await app.send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 2, mobile: false })
  await app.waitFor('museum-hours', 20_000)
  await app.evalJs(`[...document.querySelectorAll('.sidebar button, .sidebar a, .row')].find((b) => b.innerText.includes('museum-hours'))?.click()`)
  await sleep(500)
  const paneOpen = () => app.evalJs(`!!document.querySelector('.browser')`)
  check('0. the pane is closed before the agent browses', !(await paneOpen()))

  // Every question is answered yes from a terminal, and kept to be looked at.
  const asked = []
  const pending = async () => (await c.call('approval.list', { sessionId: session.id })).approvals ?? []
  const answering = (async () => {
    while (approving) {
      const [p] = await pending().catch(() => [])
      if (!p) {
        await sleep(200)
        continue
      }
      asked.push(p.request)
      await app.shot(`grants-ask-${asked.length}`)
      await inTerminal([exe, 'approve', p.request.approvalId, '--session', session.id])
      await until('the approval to go', async () => !(await pending()).some((x) => x.request.approvalId === p.request.approvalId), 15_000)
    }
  })()
  const say = (text, id) => c.call('session.submit', { sessionId: session.id, clientMsgId: id, input: { content: [{ type: 'text', text }] } })
  // A turn is over once the model has had all its script and the session rests.
  const idle = () =>
    until('the turn to end', async () => {
      if (model.script.length) return false
      const s = (await c.call('session.get', { sessionId: session.id })).session
      return s.state !== 'running' && s.state !== 'requires_action'
    }, 60_000)

  // 1. The agent opens the app, reads it (which taints the session), and goes back to
  // its front page: the pane opens by itself, and the front page asks nothing.
  model.script.push(
    { tool: step('browser_navigate', { url: `${APP}/` }) },
    { tool: step('browser_read', {}) },
    { tool: step('browser_navigate', { url: `${APP}/` }) },
    { say: 'It opens at ten.' },
  )
  await say(`Find the opening hours on ${APP.replace('http://', '')}.`, 'u1')
  await until('the pane to open by itself', paneOpen, 40_000)
  check('1. the pane opened by itself on the first browser step', true)
  await idle()
  const firstAsks = asked.length
  check('1. reading and going back to the front page asked nothing', firstAsks === 0, asked.map((r) => r.title).join(' | '))
  const rows = await app.evalJs(`[...document.querySelectorAll('.tool-row .t')].map((t) => t.innerText)`)
  check('1. each step’s row says what it did, in omni’s words', rows.some((r) => r.startsWith('Opened') || r.startsWith('Went')) && rows.some((r) => r.startsWith('Read')), JSON.stringify(rows))
  check('1. no row is an unknown item', !(await app.evalJs(`document.body.innerText.includes('Unknown item')`)))
  await app.shot('grants-1-browsed')

  // 2. The person names another site. Going there asks once, for the task; after the
  // yes, its front page asks nothing.
  model.script.push({ tool: step('browser_navigate', { url: `${OTHER}/` }) }, { tool: step('browser_navigate', { url: `${OTHER}/` }) }, { say: 'Both checked.' })
  await say(`Now check ${OTHER.replace('http://', '')} as well.`, 'u2')
  await idle()
  const siteAsks = asked.slice(firstAsks)
  if (process.env.DEBUG_DRIVE) console.error('model heard:', model.requests.at(-1).slice(-1500))
  const grant = siteAsks.find((r) => r.subject?.consequence?.grants === 'site')
  check('2. the named site was asked about once', siteAsks.length === 1, siteAsks.map((r) => r.title).join(' | '))
  check('2. the question says it is for this task', grant?.title?.includes('for this task') && grant.title.includes(OTHER), grant?.title ?? '')
  await app.shot('grants-2-done')

  const html = await app.evalJs(`document.body.innerText`)
  check('the chat holds no unknown rows', !html.includes('Unknown item'))
  if (app.problems.length) console.error('page problems:', [...new Set(app.problems)].join('\n'))
  approving = false
  await answering
} finally {
  approving = false
  c?.close()
  app?.close()
  daemon.kill()
  for (const s of sites) s.kill()
  await model.close()
  await sleep(1500)
  removeScratch(root)
}
const failed = checks.filter((x) => !x.ok)
console.log(`${checks.length - failed.length} of ${checks.length} checks passed`)
process.exit(failed.length ? 1 : 0)
