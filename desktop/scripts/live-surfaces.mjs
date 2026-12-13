// What the gallery shows from fixtures, reached for real: an MCP server's question, an
// MCP server that wants a sign-in, and a message from another session. The built app in
// real Electron, a real daemon on a scratch home, and everything else on loopback. Run
// `npm run build` first. Exits 1 if a surface doesn't arrive or doesn't work.
//   node scripts/live-surfaces.mjs <omni-binary> <out-dir>
import { execFile } from 'node:child_process'
import { mkdirSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { promisify } from 'node:util'
import { signInServer, writeAskingServer } from './lib/fake-mcp.mjs'
import { fakeModel } from './lib/fake-model.mjs'
import { openApp, putOnPath } from './lib/live.mjs'
import { answers, cleanEnv, connect, removeScratch, scratchHome, scratchRoot, serve, sleep, until } from './lib/scratch.mjs'

const run = promisify(execFile)
const [exe, out] = process.argv.slice(2)
mkdirSync(out, { recursive: true })

const root = scratchRoot('omni-surfaces-')
const model = await fakeModel({ reply: 'Done.' })
const home = scratchHome(root, model.url)
writeFileSync(join(home, 'policy'), 'peer * * allow\n') // sessions can't message each other until a rule says so
const project = join(root, 'work')
const fakes = join(root, 'bin')
mkdirSync(project)
mkdirSync(fakes)
writeFileSync(join(project, 'a.txt'), 'hello\n')
const docs = await signInServer()
writeAskingServer(join(project, 'asking.mjs')) // a server runs in the sandbox, so it has to be in the session's folder
writeFileSync(join(project, '.mcp.json'), JSON.stringify({ mcpServers: { deploys: { command: process.execPath, args: [join(project, 'asking.mjs')] }, docs: { type: 'http', url: docs.url } } }))
putOnPath(fakes, exe)
const daemon = serve(exe, home)
let app
let c
let code = 0
try {
  await until('the daemon', () => answers(home))
  app = await openApp({ root, home, out })
  const { evalJs, shot, waitFor, click, press } = app
  c = await connect(home)
  await waitFor('No sessions yet', 20_000)

  const open = async (name) => {
    await until('the row', () => evalJs(`[...document.querySelectorAll('.row')].some((r) => r.innerText.includes(${JSON.stringify(name)}))`))
    await evalJs(`[...document.querySelectorAll('.row')].find((r) => r.innerText.includes(${JSON.stringify(name)})).click()`)
    await until('the session', () => evalJs(`document.querySelector('.slot:not([hidden]) .bar-title')?.innerText === ${JSON.stringify(name)}`))
  }
  const say = async (words) => {
    await app.type('.slot:not([hidden]) .box textarea', words)
    await press('Enter')
  }
  const idle = (id) => until('the session to go quiet', async () => (await c.call('session.get', { sessionId: id })).session.state === 'idle', 20_000)
  const card = '.slot:not([hidden]) [aria-label="Approval request"]'
  // The first use of a repository's server asks, and that's a card of its own.
  const allow = () => evalJs(`[...document.querySelectorAll(${JSON.stringify(`${card} .btn`)})].find((b) => b.innerText.trim().startsWith('Allow'))?.click()`)
  const answerCardsUntil = async (selector) => {
    for (let i = 0; i < 6 && !(await evalJs(`!!document.querySelector(${JSON.stringify(selector)})`)); i++) {
      const seen = await until('what comes next', () => evalJs(`document.querySelector(${JSON.stringify(selector)}) ? 'there' : document.querySelector(${JSON.stringify(`${card} .btn`)}) ? 'card' : ''`), 15_000)
      if (seen === 'card') {
        await allow()
        await sleep(300)
      }
    }
  }

  // A server that wants a sign-in. The daemon offers it, and the app draws what it offers.
  // First, because an answer from a server taints a session, and then only a terminal can
  // say yes.
  const { session: docsSession } = await c.call('session.create', { clientMsgId: 'd', path: project, name: 'search-docs' })
  await open('search-docs')
  model.script.push({ tool: { name: 'mcp', input: { server: 'docs', tool: 'search', arguments: {} } } }, { say: 'I can’t reach that server until someone signs in.' })
  await say('Search the docs.')
  await answerCardsUntil('.slot:not([hidden]) .mcp-offer')
  await idle(docsSession.id)
  await shot('23-live-mcp-sign-in')
  await evalJs(`document.querySelector('.mcp-offer .btn').click()`)
  await until('the sign-in to ask', () => evalJs(`!!document.querySelector('.mcp-offer .mcp-ask')`), 10_000)
  await shot('24-live-mcp-sign-in-ask')
  await click('Cancel')
  await until('the question to go', () => evalJs(`!document.querySelector('.mcp-offer .mcp-ask')`), 10_000)

  // An MCP server's question, as a form, answered in the app.
  const { session } = await c.call('session.create', { clientMsgId: 'a', path: project, name: 'release-api' })
  await open('release-api')
  model.script.push({ tool: { name: 'mcp', input: { server: 'deploys', tool: 'release', arguments: {} } } }, { say: 'Released it.' })
  await say('Release the API.')
  await answerCardsUntil('.slot:not([hidden]) .ask')
  await shot('21-live-mcp-question')
  if (await evalJs(`!!document.querySelector('.slot:not([hidden]) .pill')`)) throw new Error('the pill stayed over a question you can already read')
  const sendAnswer = () => evalJs(`[...document.querySelectorAll('.btn')].find((b) => b.innerText.trim() === 'Send answer')?.disabled`)
  if (!(await sendAnswer())) throw new Error('Send answer was on with a required field empty')
  await evalJs(`(() => { const s = document.querySelector('.ask select'); Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value').set.call(s, 'staging'); s.dispatchEvent(new Event('change', { bubbles: true })) })()`)
  await sleep(100)
  await evalJs(`document.querySelector('.ask input[type=checkbox]').click()`)
  await sleep(100)
  if (await sendAnswer()) throw new Error('Send answer stayed off with the form filled in')
  await click('Send answer')
  await waitFor('Released it', 20_000)
  await idle(session.id)
  if (!model.requests.at(-1).includes('staging')) throw new Error('the answer never reached the server')
  await shot('22-live-mcp-answered')

  // That session is tainted now, so the daemon takes a yes only from a terminal, and it
  // says so first. The card offers no yes, gives the command, and a no still works.
  model.script.push({ tool: { name: 'mcp', input: { server: 'docs', tool: 'search', arguments: {} } } }, { say: 'Stopped there.' })
  await say('Search the docs too.')
  await until('a card', () => evalJs(`!!document.querySelector(${JSON.stringify(`${card} .btn`)})`), 15_000)
  const { approvalRefused: refusal } = (await c.call('session.get', { sessionId: session.id })).session
  if (!refusal?.command) throw new Error('a tainted session says nothing of what it refuses')
  await until('the card to say why', async () => (await evalJs(`document.querySelector(${JSON.stringify(`${card} .terminal-only > div`)})?.innerText`)) === refusal.reason)
  if ((await evalJs(`document.querySelector(${JSON.stringify(`${card} .terminal-cmd span`)}).innerText`)) !== refusal.command) throw new Error('the card shows another command')
  const buttons = await evalJs(`[...document.querySelectorAll(${JSON.stringify(`${card} .btn`)})].map((b) => b.innerText.trim())`)
  if (buttons.some((b) => b.startsWith('Allow')) || !buttons.includes('Reject')) throw new Error(`the card offers ${buttons}`)
  await evalJs(`(() => { const l = document.querySelector('.slot:not([hidden]) .log'); l.scrollTop = l.scrollHeight })()`)
  await sleep(200)
  await shot('27-live-tainted-card')
  await evalJs(`document.querySelector(${JSON.stringify(`${card} .copy`)}).click()`)
  await until('the copy to work', () => evalJs(`!!document.querySelector(${JSON.stringify(`${card} .copy[aria-label="Copied"]`)})`))
  const { stdout: listed } = await run(exe, ['approve', '--session', session.id], { env: cleanEnv(home) })
  if (!listed.includes('answers: allow_once')) throw new Error(`the command lists ${listed}`)
  await click('Reject')
  await waitFor('Stopped there', 20_000)
  await idle(session.id)
  if (await evalJs(`!!document.querySelector('.slot:not([hidden]) .banner.red')`)) throw new Error('a no from the app was refused')

  // Messages between sessions. Only a session can send one, so the fake model does.
  const { session: helper } = await c.call('session.create', { clientMsgId: 'b', path: project, name: 'write-the-tests' })
  const to = (await c.call('session.get', { sessionId: session.id })).session.address
  model.script.push({ tool: { name: 'message', input: { to, type: 'ask', text: 'Should a refund with a zero total count as invalid?' } } }, { say: 'Asked.' })
  await c.call('session.submit', { sessionId: helper.id, clientMsgId: 'c', input: { content: [{ type: 'text', text: 'Ask the other session about zero totals.' }] } })
  await idle(helper.id)
  await waitFor('Should a refund with a zero total', 20_000)
  await idle(session.id)
  await evalJs(`(() => { const l = document.querySelector('.slot:not([hidden]) .log'); l.scrollTop = l.scrollHeight })()`)
  await shot('25-live-peer')
  await open('write-the-tests')
  await waitFor('Ask the other session', 15_000)
  await shot('26-live-peer-sent')

  if (app.problems.length) throw new Error(`console: ${[...new Set(app.problems)].join(' | ')}`)
} catch (e) {
  console.error(e)
  await app?.shot('zz-failed').catch(() => {})
  code = 1
} finally {
  c?.close()
  app?.close()
  daemon.kill()
  await sleep(400)
  await model.close()
  await docs.close()
  removeScratch(root)
}
process.exit(code)
