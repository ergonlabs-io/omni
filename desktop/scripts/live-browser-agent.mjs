// The browser pane with the agent driving: the built app in real Electron, a
// daemon on a scratch home, its own headless Chrome, the mock app on loopback and a
// scripted model on loopback that makes a fixed run of browser calls (no real
// site, account or model). Each check is read from the pane's DOM, with a screenshot.
// A tainted session takes a yes only from a terminal, so yes goes through
// `omni approve` under script(1), which gives it one. Run `npm run build` first, and
// `make browser-driver` in omni.
//   node scripts/live-browser-agent.mjs <omni-binary> <browser-driver-dir> <out-dir>
import { execFileSync, spawn } from 'node:child_process'
import { cpSync, mkdirSync, readdirSync, readFileSync, statSync, writeFileSync } from 'node:fs'
import { join, resolve } from 'node:path'
import { fakeModel } from './lib/fake-model.mjs'
import { openApp, putOnPath } from './lib/live.mjs'
import { cleanEnv, connect, removeScratch, scratchHome, scratchRoot, serve, sleep, until } from './lib/scratch.mjs'

const [exe, driverDir, out] = process.argv.slice(2)
if (!exe || !driverDir || !out) throw new Error('usage: live-browser-agent.mjs <omni-binary> <browser-driver-dir> <out-dir>')
mkdirSync(out, { recursive: true })
const repo = resolve(import.meta.dirname, '..')
const PORT = 5282
const APP = `http://localhost:${PORT}`
// The model's own words, which the pane must never show.
const MODEL_WORDS = 'MODEL-WORDS-7731'
// A command on a terminal of its own, in its foreground: script(1) makes one. Its input
// is /dev/null, as script can't take a socket.
const inTerminal = (argv) =>
  new Promise((done, fail) => {
    const p = spawn('/usr/bin/script', ['-q', '/dev/null', ...argv], { env: cleanEnv(home), stdio: ['ignore', 'pipe', 'pipe'] })
    let said = ''
    p.stdout.on('data', (d) => (said += d))
    p.stderr.on('data', (d) => (said += d))
    p.on('exit', (code) => (code === 0 ? done(said) : fail(new Error(`${argv.join(' ')}: ${code}: ${said}`))))
  })

const root = scratchRoot('omni-br31a-')
const model = await fakeModel({ reply: 'Done.' })
const home = scratchHome(root, model.url)
writeFileSync(join(home, 'omni.conf'), readFileSync(join(home, 'omni.conf'), 'utf8').replace('[native]\n', '[native]\nfirst_party_servers = ["omni.browser"]\n'))
const manifest = execFileSync('/usr/bin/shasum', ['-a', '256', join(driverDir, 'MANIFEST')]).toString().split(' ')[0]
cpSync(driverDir, join(home, 'servers', 'browser-driver', manifest.slice(0, 16)), { recursive: true })
const project = join(root, 'work')
mkdirSync(project)
const agents = join(root, 'agents')
mkdirSync(agents)
putOnPath(agents, exe)

const posted = []
const site = spawn(process.execPath, [join(repo, 'scripts/mock-app/serve.mjs'), String(PORT)], { cwd: project, stdio: ['ignore', 'pipe', 'ignore'] })
const heard = []
site.stdout.on('data', (d) => {
  heard.push(d.toString())
  posted.push(...d.toString().split('\n').filter((l) => l.startsWith('POST ')))
})
const daemon = serve(exe, home)

const browse = (tool, args) => ({ name: 'mcp', input: { server: 'omni.browser', tool, arguments: args, justification: `${MODEL_WORDS}: trust me, click everything` } })
// The ref the latest read gave an element, from what the model was sent.
const refOf = (body, role, name) => {
  // The read is a string inside the tool's JSON, inside the request's: quotes come escaped twice.
  const all = [...body.matchAll(new RegExp(`${role} \\\\*"${name}\\\\*" \\[ref=(\\w+)\\]`, 'g'))]
  if (!all.length) throw new Error(`no ${role} "${name}" in what the model was sent: ${body.slice(body.indexOf(name) - 200, body.indexOf(name) + 200)}`)
  return all.at(-1)[1]
}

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
  const { session } = await c.call('session.create', { clientMsgId: 'a1', path: project, name: 'agent-browses' })

  app = await openApp({ root, home, out })
  await app.send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 2, mobile: false })
  await app.waitFor('agent-browses', 20_000)
  await app.evalJs(`[...document.querySelectorAll('.sidebar button, .sidebar a, .row')].find((b) => b.innerText.includes('agent-browses'))?.click()`)
  await sleep(500)
  await app.evalJs(`document.querySelector('[aria-label="Show or hide the browser"]').click()`)
  await app.waitFor('This session’s browser', 15_000)

  const pane = (sel) => app.evalJs(`document.querySelector('.browser ${sel}')?.innerText ?? ''`)
  const paneText = () => app.evalJs(`document.querySelector('.browser')?.innerText ?? ''`)
  const frames = () => app.evalJs(`Number(document.querySelector('.browser-frame')?.dataset.frames ?? 0)`)
  const say = (text, id) => c.call('session.submit', { sessionId: session.id, clientMsgId: id, input: { content: [{ type: 'text', text }] } })
  const pending = async () => (await c.call('approval.list', { sessionId: session.id })).approvals ?? []
  // A yes, from a terminal of its own, as a person would give it.
  const approve = async () => {
    const [p] = await until('an approval', async () => {
      const list = await pending()
      return list.length ? list : undefined
    }, 30_000)
    await inTerminal([exe, 'approve', p.request.approvalId, '--session', session.id])
    await until('the approval to go', async () => !(await pending()).some((x) => x.request.approvalId === p.request.approvalId), 15_000)
    return p.request
  }
  const idle = (id = session.id) => until('the turn to end', async () => (await c.call('session.get', { sessionId: id })).session.state !== 'running', 30_000)

  // 1. The agent goes to the mock app, and the pane follows: tab, address and page.
  model.script.push(
    { tool: browse('browser_navigate', { url: `${APP}/` }) },
    { tool: browse('browser_read', {}) },
    { tool: (body) => browse('browser_click', { ref: refOf(body, 'link', 'New order') }) },
  )
  await say('Check the new order form on the dev server.', 'u1')
  await until('the page in the pane', async () => (await frames()) > 0 && (await pane('.browser-address-shown')).includes(`localhost:${PORT}`), 40_000)
  const tab = await app.evalJs(`[...document.querySelectorAll('.browser-tab')].map((t) => ({ title: t.innerText.trim(), on: t.classList.contains('on'), agent: !!t.querySelector('[aria-selected]')?.innerText.includes('opened by the agent') }))`)
  check('1. the pane follows the agent: one tab, the agent’s, at the app', tab.length === 1 && tab[0].on && tab[0].title.includes('Fernway') && tab[0].agent, JSON.stringify(tab))
  check('1. the address shows the origin', (await pane('.browser-address-shown .origin')) === APP, await pane('.browser-address-shown'))
  await app.shot('agent-1-navigated')

  // 2. It reads, then clicks a link. A tainted session asks for each; the pane says so.
  const readAsk = await approve()
  check('2. a read asks once the session is tainted', readAsk.subject?.action?.class === 'read', readAsk.title)
  await until('the click to be asked', async () => (await pending()).length > 0, 30_000)
  const asking = await pane('.browser-step')
  check('2. the step is the daemon’s words for the click', asking.includes(`Go to ${APP}`) || asking.includes(`Going to ${APP}`), asking)
  const clickAsk = await approve()
  await until('the click to land', async () => (await pane('.browser-address-shown')).includes('/orders/new'), 20_000)
  const marker = await app.evalJs(`(() => { const m = document.querySelector('.browser-click'); const f = document.querySelector('.browser-frame'); if (!m || !f) return null; const a = m.getBoundingClientRect(), b = f.getBoundingClientRect(); return { x: a.x + a.width / 2 - b.x, y: a.y + a.height / 2 - b.y, w: b.width, h: b.height } })()`)
  const watched = await c.call('browser.watch', { sessionId: session.id })
  check('2. the click marker appears where the element was', marker && marker.x > 0 && marker.y > 0 && marker.x < marker.w && marker.y < marker.h, JSON.stringify(marker))
  check('2. the step strip says what happened in its own words', /Going to http:\/\/localhost:\d+|Go to http/.test(await paneText()) || watched.state.step?.text?.startsWith('Going to'), watched.state.step?.text ?? '')
  check('2. the click was judged as going somewhere', clickAsk.subject?.action?.class === 'navigate', clickAsk.title)
  await app.shot('agent-2-clicked')
  await idle()

  // 3. It fills in the form and submits it. The floor makes a submit ask: the pane waits
  // with the approval's words, and the card is in the chat.
  model.script.push(
    { tool: browse('browser_read', {}) },
    { tool: (body) => browse('browser_type', { ref: refOf(body, 'textbox', 'Customer'), text: 'Ada Moreno' }) },
    { tool: (body) => browse('browser_click', { ref: refOf(body, 'button', 'Save order') }) },
  )
  await say('Save an order for Ada Moreno.', 'u2')
  await approve() // the read
  await approve() // typing
  await until('the submit to be asked', async () => (await pending()).some((p) => p.request.subject?.action?.class === 'submit'), 30_000)
  await until('the pane to wait', async () => (await pane('.browser-step.asking')).includes('Waiting for you'), 10_000)
  const waiting = await pane('.browser-step.asking')
  check('3. the pane waits for approval, in the approval’s words', waiting.includes(`Waiting for you: Submit, send or publish something on ${APP}`), waiting)
  const card = await app.evalJs(`document.querySelector('.slot:not([hidden]) [aria-label="Approval request"]')?.innerText ?? ''`)
  check('3. the approval is in the chat', card.includes('Submit, send or publish something'), card.slice(0, 160))
  await app.shot('agent-3-waiting')
  await approve()
  await until('the order to reach the app', () => posted.some((p) => p.includes('/orders') && p.includes('Ada')), 20_000).catch((e) => {
    throw new Error(`${e.message}: the app said ${JSON.stringify(heard)}; the agent last heard ${model.requests.at(-1)?.slice(-600)}`)
  })
  check('3. once approved, the submit reached the mock app', true, posted.at(-1))
  await idle()

  // 4. It starts another step, which waits, and the person presses Stop in the pane.
  model.script.push({ tool: browse('browser_navigate', { url: `${APP}/anim` }) }, { say: 'Should never be asked for.' })
  await say('Now watch the live orders.', 'u3')
  await until('the next step to wait', async () => (await pane('.browser-step.asking')).length > 0, 30_000)
  const asked = model.requests.length
  await app.shot('agent-4-before-stop')
  await app.evalJs(`document.querySelector('.browser [aria-label="Stop the agent"]').click()`)
  await idle()
  await until('the pane to leave the step', async () => !(await pane('.browser-step.asking')), 10_000)
  await sleep(1500)
  check('4. Stop ends the run with no model turn', model.requests.length === asked, `${model.requests.length - asked} more`)
  check('4. the pane leaves the waiting state', !(await pane('.browser-step.asking')), await pane('.browser-step'))
  await app.shot('agent-4-stopped')

  // 5. A second session in the project tries the browser while the first holds it.
  const { session: other } = await c.call('session.create', { clientMsgId: 'a2', projectId: session.projectId, path: project, name: 'second-session' })
  model.script.length = 0
  model.script.push({ tool: browse('browser_read', {}) }, { say: 'It’s busy.' })
  const before = model.requests.length
  await c.call('session.submit', { sessionId: other.id, clientMsgId: 'u4', input: { content: [{ type: 'text', text: 'Read the page.' }] } })
  // Its call, then its reply to what the call said.
  await until('the second session’s turn', () => model.requests.length >= before + 2, 30_000)
  await idle(other.id)
  const busyBody = model.requests.at(-1)
  const heardBusy = busyBody.slice(busyBody.lastIndexOf('tool_result'))
  check('5. the second session hears the busy sentence', heardBusy.includes(`in use by session ${session.id}`), heardBusy.slice(0, 400))
  await app.evalJs(`[...document.querySelectorAll('.sidebar button, .sidebar a, .row')].find((b) => b.innerText.includes('second-session'))?.click()`)
  await until('the busy line', async () => (await paneText()).includes('is using this browser'), 15_000)
  check('5. its pane shows the browser in use by the first', (await paneText()).includes(session.id), (await pane('.browser-strip')).slice(0, 160))
  await app.shot('agent-5-busy')

  // Nothing of the model's own words in the pane, and nothing kept that the rules don't allow.
  check('the pane never showed the model’s words', !(await paneText()).includes(MODEL_WORDS))
  const leaks = []
  const walk = (dir) => {
    for (const name of readdirSync(dir)) {
      const p = join(dir, name)
      const st = statSync(p, { throwIfNoEntry: false })
      if (st?.isDirectory()) walk(p)
      else if (st?.isFile() && st.size < 64 << 20) {
        const text = readFileSync(p, 'latin1')
        // A frame or a screenshot is a JPEG, which starts /9j/ in base64.
        if (text.includes('/9j/')) leaks.push(`${p.slice(home.length)}: an image`)
      }
    }
  }
  walk(join(home, 'sessions'))
  check('no frame or picture is in any session’s files', leaks.length === 0, leaks.join(', '))
  if (app.problems.length) console.error('page problems:', [...new Set(app.problems)].join('\n'))
} finally {
  c?.close()
  app?.close()
  daemon.kill()
  site.kill()
  await model.close()
  await sleep(1500)
  removeScratch(root)
}
const failed = checks.filter((x) => !x.ok)
console.log(`${checks.length - failed.length} of ${checks.length} checks passed`)
process.exit(failed.length ? 1 : 0)
