// A real, unmodified MCP server reaching the real app: server-everything from omni's
// pinned download (internal/mcp/testdata/real), a real daemon on a scratch home running
// it in its sandbox, the built app in real Electron, and a model on loopback. The
// question, the form with every field type, and a request for a model's time. Run
// `npm run build` first. Exits 1 if any of it doesn't arrive or doesn't work.
//   node scripts/live-real-mcp.mjs <omni-binary> <packages-dir> <out-dir>
import { cpSync, mkdirSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { fakeModel } from './lib/fake-model.mjs'
import { openApp, putOnPath } from './lib/live.mjs'
import { answers, connect, removeScratch, scratchHome, scratchRoot, serve, sleep, until } from './lib/scratch.mjs'

const [exe, packages, out] = process.argv.slice(2)
mkdirSync(out, { recursive: true })

const root = scratchRoot('omni-real-mcp-')
const model = await fakeModel({ reply: 'Done.' })
const home = scratchHome(root, model.url)
const project = join(root, 'work')
const fakes = join(root, 'bin')
mkdirSync(project)
mkdirSync(fakes)
// A server runs in the sandbox, so it has to be in the session's folder. Copied, not run.
cpSync(join(packages, 'node_modules'), join(project, 'servers/node_modules'), { recursive: true, verbatimSymlinks: true })
const entry = join(project, 'servers/node_modules/@modelcontextprotocol/server-everything/dist/index.js')
writeFileSync(join(project, '.mcp.json'), JSON.stringify({ mcpServers: { everything: { command: process.execPath, args: [entry, 'stdio'] } } }))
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
  const session = async (name, tool, args = {}, between = []) => {
    const { session } = await c.call('session.create', { clientMsgId: name, path: project, name })
    await open(name)
    model.script.push({ tool: { name: 'mcp', input: { server: 'everything', tool, arguments: args } } }, ...between, { say: `Finished ${name}.` })
    await say(`Run ${tool}.`)
    return session.id
  }
  const idle = (id) => until('the session to go quiet', async () => (await c.call('session.get', { sessionId: id })).session.state === 'idle', 30_000)
  const card = '.slot:not([hidden]) [aria-label="Approval request"]'
  const allow = () => evalJs(`[...document.querySelectorAll(${JSON.stringify(`${card} .btn`)})].find((b) => b.innerText.trim().startsWith('Allow'))?.click()`)
  // Starting the server and calling its tool each ask, and that's a card of its own.
  const answerCardsUntil = async (selector) => {
    for (let i = 0; i < 6 && !(await evalJs(`!!document.querySelector(${JSON.stringify(selector)})`)); i++) {
      const seen = await until('what comes next', () => evalJs(`document.querySelector(${JSON.stringify(selector)}) ? 'there' : document.querySelector(${JSON.stringify(`${card} .btn`)}) ? 'card' : ''`), 30_000)
      if (seen === 'card') {
        await allow()
        await sleep(300)
      }
    }
  }
  const question = '.slot:not([hidden]) [aria-label="Question from a server"]'
  const setInput = (label, value) =>
    evalJs(`(() => {
      const row = [...document.querySelectorAll('${question} .ask label')].find((l) => !${JSON.stringify(label)} || l.firstElementChild.innerText.replace(' · Required', '') === ${JSON.stringify(label)})
      const input = row.querySelector('input')
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(input, ${JSON.stringify(value)})
      input.dispatchEvent(new Event('input', { bubbles: true }))
    })()`)
  const lastToolResult = () => model.requests.at(-1)
  const sends = () => evalJs(`[...document.querySelectorAll('${question} .btn')].find((b) => b.innerText.trim() === 'Send answer')?.disabled === false`)

  // Two questions in one call, the second using the first's answer.
  const steps = await session('two-questions', 'trigger-multi-step-elicitation')
  await answerCardsUntil(question)
  await until('the server to be named', () => evalJs(`document.querySelector('${question}').innerText.includes('everything is asking you a question')`))
  await shot('real-1-first-question')
  await setInput('', 'Ada')
  await until('the answer to be sendable', sends)
  await click('Send answer')
  await until('the second question', () => evalJs(`document.querySelector('${question}')?.innerText.includes('Thanks, Ada')`), 15_000)
  await shot('real-2-second-question')
  await until('a choice', () => evalJs(`!!document.querySelector('${question} .ask')`))
  await evalJs(`(() => {
    const s = document.querySelector('${question} .ask select')
    if (s) { Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value').set.call(s, s.options[s.options.length - 1].value); s.dispatchEvent(new Event('change', { bubbles: true })) }
  })()`)
  if (!(await evalJs(`!!document.querySelector('${question} .ask select')`))) await setInput('', 'green')
  await until('the answer to be sendable', sends)
  await click('Send answer')
  await waitFor('Finished two-questions', 30_000)
  await idle(steps)
  if (!/Ada.s favorite color is/.test(lastToolResult())) throw new Error(`the answers never reached the server: ${lastToolResult().slice(-400)}`)

  // The form with one of every field type, which is what a server can really send.
  const form = await session('every-field', 'trigger-elicitation-request')
  await answerCardsUntil(question)
  if (await evalJs(`document.querySelector('${question}').innerText.includes("can't be shown")`)) throw new Error('the form could not be drawn')
  await shot('real-3-every-field')
  // The server lists its required name first. Sorted, it would come down the form.
  const first = await evalJs(`document.querySelector('${question} .ask label').firstElementChild.innerText.replace(' · Required', '')`)
  if (first !== 'String') throw new Error(`the form started with ${first}, not the server's first field`)
  if (await sends()) throw new Error('Send answer was on with the required name empty')
  await setInput('String', 'Ada Lovelace') // the required one
  await until('the answer to be sendable', sends)
  await evalJs(`[...document.querySelectorAll('${question} .ask-group label')].find((l) => l.innerText.includes('Piano')).querySelector('input').click()`)
  await evalJs(`[...document.querySelectorAll('${question} .ask-group label')].find((l) => l.innerText.includes('Salmon')).querySelector('input').click()`)
  await sleep(100)
  await click('Send answer')
  await waitFor('Finished every-field', 30_000)
  await idle(form)
  for (const want of ['Name: Ada Lovelace', 'Favorite instruments: Guitar, Piano', 'Favorite fish: fish-1, fish-2', 'Favorite integer: 42', 'It was a dark and stormy night']) {
    if (!lastToolResult().includes(want)) throw new Error(`no ${want} in what the server said: ${lastToolResult().slice(-600)}`)
  }
  await shot('real-4-answered')

  // Saying no.
  const no = await session('say-no', 'trigger-elicitation-request')
  await answerCardsUntil(question)
  await click('Decline')
  await waitFor('Finished say-no', 30_000)
  await idle(no)
  if (!/declin/i.test(lastToolResult())) throw new Error(`the server didn't hear a no: ${lastToolResult().slice(-300)}`)

  // A request for a model's time. The answer comes from the model on loopback.
  const sampled = await session('model-time', 'trigger-sampling-request', { prompt: 'Name a colour.' }, [{ say: 'Teal, from the loopback model.' }])
  const showsPrompt = () => evalJs(`[...document.querySelectorAll(${JSON.stringify(card)})].some((e) => e.innerText.includes('wants a model to answer') && e.innerText.includes('Name a colour.'))`)
  await until('the whole prompt to show', async () => (await showsPrompt()) || ((await allow()), false), 30_000)
  await shot('real-5-sampling')
  await allow()
  await waitFor('Finished model-time', 30_000)
  await idle(sampled)
  if (!lastToolResult().includes('Teal, from the loopback model.')) throw new Error(`the server never got the model's answer: ${lastToolResult().slice(-400)}`)

  if (app.problems.length) throw new Error(`console: ${[...new Set(app.problems)].join(' | ')}`)
  console.log('a real server reached the app: questions, every field type, a no, and sampling')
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
  removeScratch(root)
}
process.exit(code)
