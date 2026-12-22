// One press for a browser step, two for a command, in a tainted session: the built app
// in real Electron, a daemon on a scratch home, its own headless Chrome, a mock app on
// loopback and a scripted model on loopback (no real site, account or model).
//
// The daemon is built with the omni_contract tag, whose prompt writes what omni's
// dialog would show to a file and answers as the file "answer" beside it says, and
// which takes an app under OMNI_CONTRACT_SIGNED_APP as omni's signed app, since this
// Electron isn't signed (a release checks the code signature instead). With omnibench
// and OMNI_BENCH_BROWSER=loopback:5284 the browser stays at the mock level. The person's
// press is a real click, sent through the browser's input as a mouse would.
//   go build -tags 'omni_contract omnibench' -o <omni> ./cmd/omni   (in omni)
//   node scripts/live-one-press.mjs <omni-binary> <browser-driver-dir> <out-dir>
// It drives the packaged app, since only a packaged app offers the person's yes: run
// `OMNI_NO_BUNDLES=1 npm run package` first, and `make browser-driver` in omni. Build
// the daemon at the app's version (-ldflags "-X main.version=<version>"), so the app
// keeps it.
import { execFileSync, spawn } from 'node:child_process'
import { cpSync, existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from 'node:fs'
import { join, resolve } from 'node:path'
import { fakeModel } from './lib/fake-model.mjs'
import { openApp, putOnPath } from './lib/live.mjs'
import { connect, removeScratch, scratchHome, scratchRoot, serve, sleep, until } from './lib/scratch.mjs'

const [exe, driverDir, out] = process.argv.slice(2)
if (!exe || !driverDir || !out) throw new Error('usage: live-one-press.mjs <omni-binary> <browser-driver-dir> <out-dir>')
mkdirSync(out, { recursive: true })
const repo = resolve(import.meta.dirname, '..')
const PORT = 5284
const APP = `http://localhost:${PORT}`
const OTHER = `http://127.0.0.1:${PORT}`

const root = scratchRoot('omni-onepress-')
const model = await fakeModel({ reply: 'Done.' })
const home = scratchHome(root, model.url)
writeFileSync(join(home, 'omni.conf'), readFileSync(join(home, 'omni.conf'), 'utf8').replace('[native]\n', '[native]\nfirst_party_servers = ["omni.browser"]\n'))
const manifest = execFileSync('/usr/bin/shasum', ['-a', '256', join(driverDir, 'MANIFEST')]).toString().split(' ')[0]
cpSync(driverDir, join(home, 'servers', 'browser-driver', manifest.slice(0, 16)), { recursive: true })
const runtimeDir = join(driverDir, '..', 'node-runtime', 'darwin-arm64')
const runtime = execFileSync('/usr/bin/shasum', ['-a', '256', join(runtimeDir, 'MANIFEST')]).toString().split(' ')[0]
cpSync(runtimeDir, join(home, 'servers', 'node-runtime', runtime.slice(0, 16)), { recursive: true })
// Every command in a tainted session asks, as in the approvals contract.
writeFileSync(join(home, 'policy'), 'tool bash tainted ask\n', { mode: 0o600 })
const project = join(root, 'work')
mkdirSync(project)
const agents = join(root, 'agents')
mkdirSync(agents)
putOnPath(agents, exe)

// omni's dialog, as the contract build shows it: a file for each time it asks.
const prompts = join(root, 'prompts')
mkdirSync(prompts, { mode: 0o700 })
writeFileSync(join(prompts, 'answer'), 'allow')
const dialogs = () => readdirSync(prompts).filter((f) => f.startsWith('asked-'))
process.env.OMNI_CONTRACT_PROMPT = prompts
// The packaged app, ad hoc signed, stands for the signed one.
const bundle = join(repo, 'dist/mac-arm64/omni.app')
process.env.OMNI_CONTRACT_SIGNED_APP = bundle
process.env.OMNI_BENCH_BROWSER = `loopback:${PORT}`
if (!existsSync(bundle)) throw new Error(`no packaged app at ${bundle}`)

const site = spawn(process.execPath, [join(repo, 'scripts/mock-app/serve.mjs'), String(PORT)], { cwd: project, stdio: 'ignore' })
const daemon = serve(exe, home)
const step = (name, input) => ({ name, input })

const checks = []
const check = (name, ok, detail = '') => {
  checks.push({ name, ok: !!ok, detail })
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${name}${detail ? `: ${detail}` : ''}`)
}

let app
let c
try {
  c = await until('the daemon', async () => {
    try {
      return await connect(home)
    } catch {
      return undefined
    }
  }, 20_000)
  const { session } = await c.call('session.create', { clientMsgId: 'p1', path: project, name: 'one-press' })
  const sessionId = session.id
  app = await openApp({ root, home, out, electronPath: join(bundle, 'Contents/MacOS/omni') })
  await app.send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 2, mobile: false })
  await app.waitFor('one-press', 20_000)
  await app.evalJs(`[...document.querySelectorAll('.sidebar button, .sidebar a, .row')].find((b) => b.innerText.includes('one-press'))?.click()`)
  await sleep(500)

  const pending = async () => (await c.call('approval.list', { sessionId })).approvals ?? []
  const say = (text, id) => c.call('session.submit', { sessionId, clientMsgId: id, input: { content: [{ type: 'text', text }] } })
  // A real click on the card's Allow, through the browser's input as a mouse would.
  const pressAllow = async () => {
    const box = await until('Allow on the card', () =>
      app.evalJs(`(() => { const b = [...document.querySelectorAll('button')].find((x) => x.innerText.trim().startsWith('Allow') && !x.disabled); if (!b) return undefined; b.scrollIntoView({ block: 'center' }); const r = b.getBoundingClientRect(); return { x: r.x + r.width / 2, y: r.y + r.height / 2 } })()`),
    20_000)
    await app.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: box.x, y: box.y })
    // The press is bound to the button the page said the pointer is over, and only once
    // it has been there a moment (daemon.ts DWELL), as a person's hand would be.
    await new Promise((r) => setTimeout(r, 1000))
    await app.send('Input.dispatchMouseEvent', { type: 'mousePressed', x: box.x, y: box.y, button: 'left', clickCount: 1 })
    await app.send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: box.x, y: box.y, button: 'left', clickCount: 1 })
  }
  const answered = (approvalId) => until('the approval to go', async () => !(await pending()).some((x) => x.request.approvalId === approvalId), 20_000)

  // 1. The agent opens the app and reads it, which taints the session, then goes to
  // another site, which asks.
  model.script.push(
    { tool: step('browser_navigate', { url: `${APP}/` }) },
    { tool: step('browser_read', {}) },
    { tool: step('browser_navigate', { url: `${OTHER}/` }) },
    { say: 'Both checked.' },
  )
  await say(`Find the opening hours on ${APP.replace('http://', '')}, then check ${OTHER.replace('http://', '')}.`, 'u1')
  const [browse] = await until('the browser step to ask', async () => {
    const p = await pending()
    return p.length ? p : undefined
  }, 60_000)
  check('1. the session is tainted', (await c.call('session.get', { sessionId })).session.tainted)
  check('1. the browser step asks', browse.request.subject?.type === 'action' || !!browse.request.subject?.action, JSON.stringify(browse.request.subject ?? {}).slice(0, 200))
  await app.shot('onepress-1-asks')
  const before = dialogs().length
  await pressAllow()
  await answered(browse.request.approvalId)
  check('1. one press in the app answered the browser step', true)
  check('1. and omni showed no dialog', dialogs().length === before, dialogs().join(', '))
  await until('the turn to end', async () => model.script.length === 0 && (await c.call('session.get', { sessionId })).session.state === 'idle', 60_000)
  await app.shot('onepress-1-done')

  // 2. A command in the same session asks, and still takes omni's dialog as well.
  model.script.push({ run: 'echo allowed > allowed.txt' }, { say: 'Wrote it.' })
  await say('Write allowed.txt.', 'u2')
  const [command] = await until('the command to ask', async () => {
    const p = await pending()
    return p.length ? p : undefined
  }, 60_000)
  check('2. the command asks', command.request.subject?.type === 'tool', command.request.subject?.type)
  // A press for another approval is spent by then, and the press guard is three seconds.
  await sleep(3_100) // sleep: the app's last press must have aged out, so this one is fresh
  await pressAllow()
  await answered(command.request.approvalId)
  const shown = dialogs().slice(before)
  check('2. the press in the app put up omni’s dialog, and Allow there answered it', shown.length === 1, shown.join(', '))
  check('2. the dialog named the command', shown.length === 1 && readFileSync(join(prompts, shown[0]), 'utf8').includes('echo allowed > allowed.txt'))
  await until('the command to run', async () => existsSync(join(project, 'allowed.txt')), 30_000)
  check('2. the command ran', true)
  await app.shot('onepress-2-done')
  if (app.problems.length) console.error('page problems:', [...new Set(app.problems)].join('\n'))
} catch (error) {
  check('the drive finished', false, error.stack ?? error.message)
  console.error('buttons:', await app?.evalJs(`[...document.querySelectorAll('button')].map((b) => b.innerText.trim() + (b.disabled ? ' (off)' : '')).filter(Boolean).join(' | ')`).catch(() => ''))
  // What the session did instead, to say why.
  const read = await c?.call('session.list', {}).then(async ({ sessions }) => {
    const id = sessions?.find((s) => s.name === 'one-press')?.id
    return id ? c.call('session.read', { sessionId: id, from: 1 }) : undefined
  }).catch((e) => console.error(e.message))
  for (const { item } of read?.entries ?? []) console.error(`  ${item?.kind}: ${JSON.stringify(item).slice(0, 300)}`)
} finally {
  c?.close()
  app?.close()
  daemon.kill()
  site.kill()
  await model.close()
  await sleep(1500) // sleep: let Electron and the daemon let go of the scratch home
  if (!process.env.KEEP_SCRATCH) removeScratch(root)
  else console.error(`kept ${root}`)
}
const failed = checks.filter((x) => !x.ok)
console.log(`${checks.length - failed.length} of ${checks.length} checks passed`)
process.exit(failed.length ? 1 : 0)
