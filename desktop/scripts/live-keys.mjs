// The keyboard, used rather than read: real key events through the browser in real
// Electron, against a daemon on a scratch home and a model on loopback. `npm run build`
// first. Exits 1 if anything a person would notice is wrong.
//   node scripts/live-keys.mjs <omni-binary>
import { mkdirSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { fakeModel } from './lib/fake-model.mjs'
import { openApp, putOnPath } from './lib/live.mjs'
import { answers, connect, removeScratch, scratchHome, scratchRoot, serve, sleep, until } from './lib/scratch.mjs'

const [exe] = process.argv.slice(2)
const META = 4
const SHIFT = 8

const results = []
const check = (name, ok, detail = '') => {
  results.push({ name, ok })
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${name}${ok || !detail ? '' : `: ${detail}`}`)
}

const root = scratchRoot('omni-keys-')
const reply = 'Done. The **fake model** answered.\n\n```sh\ngo test ./...\n```\n\nA [link](https://example.test) too.'
const model = await fakeModel({ reply })
const home = scratchHome(root, model.url)
const project = join(root, 'work')
const fakes = join(root, 'bin')
mkdirSync(project)
mkdirSync(fakes)
writeFileSync(join(project, 'a.txt'), 'hello\n')
putOnPath(fakes, exe)
const daemon = serve(exe, home)
let app
let c
try {
  await until('the daemon', () => answers(home))
  app = await openApp({ root, home, out: root })
  const { evalJs, press, send, waitFor } = app
  c = await connect(home)
  const tab = (shift) => press('Tab', shift ? SHIFT : 0)
  const focused = () => evalJs(`(() => { const e = document.activeElement; return e === document.body ? 'body' : (e.getAttribute('aria-label') || e.innerText || e.placeholder || e.tagName).trim().slice(0, 40) })()`)
  const inside = (selector) => evalJs(`!!document.activeElement?.closest(${JSON.stringify(selector)})`)
  const typing = () => evalJs(`document.activeElement?.matches('.box textarea') ?? false`)
  const settle = () => sleep(120)
  const key = async (k, mods) => {
    await press(k, mods)
    await settle()
  }

  // A focused control has to look different from the same control with no focus. The box
  // around the composer counts, as it's what shows where you're typing.
  const looksFocused = `(() => {
    const e = document.activeElement
    if (e === document.body) return true
    const read = () => [e, e.closest('.box')].filter(Boolean).map((el) => { const s = getComputedStyle(el); return [s.outlineStyle === 'none' ? '' : s.outlineColor, s.boxShadow, s.backgroundColor].join('|') }).join('|')
    const label = (e.getAttribute('aria-label') || e.innerText || e.placeholder || e.tagName).trim().slice(0, 30)
    const on = read()
    e.blur()
    const off = read()
    e.focus()
    return { label, marked: on !== off }
  })()`
  // Tab until it comes round again, or a stop can't be told from nothing.
  const walk = async (max = 60) => {
    const stops = []
    const unmarked = []
    for (let i = 0; i < max; i++) {
      await tab()
      await sleep(180)
      const f = await evalJs(looksFocused)
      if (f === true) continue
      if (stops.at(0) === f.label && stops.length > 2) break
      stops.push(f.label)
      if (!f.marked) unmarked.push(f.label)
    }
    return { stops, unmarked }
  }

  await waitFor('No sessions yet', 20_000)

  // Two sessions, one with changes to look at and one waiting on a person.
  const { session } = await c.call('session.create', { clientMsgId: 'a', path: project, name: 'first', input: { content: [{ type: 'text', text: 'Say hello.' }] } })
  await until('the first turn', async () => (await c.call('session.get', { sessionId: session.id })).session.state === 'idle', 20_000)
  model.script.push({ run: 'printf one > b.txt' }, { say: Array.from({ length: 6 }, () => reply).join('\n\n') })
  await c.call('session.submit', { sessionId: session.id, clientMsgId: 'b', input: { content: [{ type: 'text', text: 'Write a file.' }] } })
  await until('the second turn', async () => (await c.call('session.get', { sessionId: session.id })).session.state === 'idle', 20_000)
  await until('a row', () => evalJs(`document.querySelectorAll('.row').length === 1`))

  // The palette finds a session and lands you ready to type.
  await key('k', META)
  check('⌘K opens the palette with its input focused', await inside('.palette'))
  await press('Tab')
  await settle()
  check('Tab stays in the palette', await inside('.palette'), await focused())
  await evalJs(`document.querySelector('.palette input').focus()`)
  await key('ArrowDown')
  await key('ArrowUp')
  await key('Enter')
  await until('the session', () => evalJs(`!!document.querySelector('.slot:not([hidden]) .session')`))
  await settle()
  check('Opening a session from the palette lands in the message box', await typing(), await focused())

  // Every stop in the window, forwards, with a visible mark on each.
  await evalJs(`document.body.focus(); document.activeElement.blur()`)
  const { stops: seen, unmarked } = await walk()
  console.log(`tab stops: ${seen.join(' · ').replace(/\n/g, ' ')}`)
  check('Every Tab stop shows a mark', unmarked.length === 0, unmarked.join(', '))
  check('Tab reaches the sidebar, the transcript and the composer', ['Session transcript', 'Message', 'New session'].every((l) => seen.includes(l)), seen.join(', '))

  // Dialogs, in and out.
  await evalJs(`document.querySelector('.box textarea').focus()`)
  await sleep(50)
  await key('n', META)
  check('⌘N opens New session with the prompt focused', await inside('.sheet'), await focused())
  const stops = []
  for (let i = 0; i < 12; i++) {
    await tab()
    await sleep(30)
    stops.push(await inside('.sheet'))
  }
  check('Tab stays in New session', stops.every(Boolean), await focused())
  await key('Escape')
  check('Esc closes New session', !(await evalJs(`!!document.querySelector('.sheet')`)))
  check('Closing New session gives focus back', await typing(), await focused())

  await evalJs(`document.querySelector('.box textarea').blur()`)
  await key('?')
  check('? opens the shortcuts', await evalJs(`!!document.querySelector('.sheet')`))
  check('The shortcuts take focus', await inside('.sheet'), await focused())
  await key('Escape')
  check('Esc closes the shortcuts', !(await evalJs(`!!document.querySelector('.sheet')`)))

  await evalJs(`document.querySelector('.box textarea').focus()`)
  await key(',', META)
  check('⌘, opens Settings', await evalJs(`!!document.querySelector('.settings')`))
  const inSettings = []
  for (let i = 0; i < 16; i++) {
    await tab()
    await sleep(30)
    inSettings.push(await inside('.settings'))
  }
  check('Tab stays in Settings', inSettings.every(Boolean), await focused())
  for (const section of ['Models & accounts', 'MCP servers', 'General', 'Notifications']) {
    await app.click(section)
    await sleep(300)
    const { stops, unmarked: missed } = await walk(20)
    check(`Every stop in ${section} shows a mark`, missed.length === 0 && stops.length > 2, `${missed.join(', ')} of ${stops.join(', ')}`)
  }
  await key('Escape')
  check('Esc closes Settings', !(await evalJs(`!!document.querySelector('.settings')`)))
  check('Closing Settings gives focus back', await typing(), await focused())

  // The session menu.
  await evalJs(`document.querySelector('.menu-trigger').focus()`)
  await key('Enter')
  check('Enter opens the session menu on its first item', await inside('.menu'), await focused())
  await key('ArrowDown')
  await key('Escape')
  check('Esc closes the menu and returns to its button', await evalJs(`!document.querySelector('.menu') && document.activeElement.matches('.menu-trigger')`), await focused())

  // Panes.
  const sidebar = () => evalJs(`!!document.querySelector('.side')`)
  await key('b', META)
  check('⌘B hides the sidebar', !(await sidebar()))
  await key('b', META)
  check('⌘B shows it again', await sidebar())
  const rail = () => evalJs(`!!document.querySelector('.slot:not([hidden]) .rail')`)
  const before = await rail()
  await key('\\', META)
  check('⌘\\ toggles the details', (await rail()) !== before)
  await key('\\', META)

  // The diff, and back.
  await evalJs(`document.querySelector('.box textarea').focus()`)
  await key('d', META | SHIFT)
  const diffOpen = await evalJs(`!!document.querySelector('.diff')`)
  check('⌘⇧D opens Changes', diffOpen)
  if (diffOpen) {
    await key('Escape')
    check('Esc closes Changes', !(await evalJs(`!!document.querySelector('.diff')`)))
    check('Closing Changes gives focus back', await typing(), await focused())
  }

  // The composer.
  await evalJs(`document.querySelector('.box textarea').focus()`)
  const value = () => evalJs(`document.querySelector('.slot:not([hidden]) .box textarea').value`)
  await send('Input.insertText', { text: 'one' })
  await key('Enter', SHIFT)
  await send('Input.insertText', { text: 'two' })
  await settle()
  check('Shift-Enter makes a new line', (await value()) === 'one\ntwo', JSON.stringify(await value()))
  await evalJs(`(() => { const t = document.querySelector('.box textarea'); Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set.call(t, ''); t.dispatchEvent(new Event('input', { bubbles: true })) })()`)
  await settle()
  await key('ArrowUp')
  check('Up recalls the last message', (await value()) === 'Write a file.', JSON.stringify(await value()))
  await evalJs(`(() => { const t = document.querySelector('.box textarea'); Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set.call(t, ''); t.dispatchEvent(new Event('input', { bubbles: true })) })()`)

  // Reading back without leaving the box.
  await evalJs(`document.querySelector('.slot:not([hidden]) .box textarea').focus()`)
  await app.resize(1280, 420)
  await sleep(300)
  const top = () => evalJs(`document.querySelector('.slot:not([hidden]) .log').scrollTop`)
  const from = await top()
  await key('PageUp')
  await sleep(200)
  check('Page Up from the box scrolls the transcript', (await top()) < from, `${from} to ${await top()}`)
  await key('PageDown')
  await sleep(200)
  check('Page Down brings it back', (await top()) >= from - 2, `${await top()}`)
  await app.resize(1280, 820)
  await sleep(200)

  // A live region for what needs you, and nothing takes focus.
  model.script.push({ run: { command: 'curl https://example.test/health', escalate: 'network', justification: 'The health check needs the network.' } }, { say: 'It ran.' })
  await send('Input.insertText', { text: 'Run a command.' })
  await key('Enter')
  await waitFor('Allow', 20_000)
  await settle()
  check('A new card takes no focus', await typing(), await focused())
  const said = await evalJs(`document.querySelector('.slot:not([hidden]) [role="status"].sr-only')?.innerText ?? ''`)
  check('A new card is announced', said.includes('approval'), JSON.stringify(said))
  await evalJs(`[...document.querySelectorAll('.card .btn')].find((x) => x.innerText.trim().startsWith('Allow')).focus()`)
  await key(' ')
  await waitFor('It ran', 20_000)
  check('Space on Allow answers it', true)
  await until('idle', async () => (await c.call('session.get', { sessionId: session.id })).session.state === 'idle', 20_000)
  check('Answering leaves focus in the message box', await typing(), await focused())

  // ⌘. and Esc both stop, from the box, and both show it's stopping.
  for (const [name, stop] of [['⌘.', () => key('.', META)], ['Esc', () => key('Escape')]]) {
    model.script.push({ hang: true })
    await evalJs(`document.querySelector('.slot:not([hidden]) .box textarea').focus()`)
    await send('Input.insertText', { text: `Hold on (${name}).` })
    await key('Enter')
    await until('the turn', () => evalJs(`!!document.querySelector('[aria-label="Stop"]')`), 15_000)
    await stop()
    const stopping = await evalJs(`!!document.querySelector('[aria-label="Stopping…"]') || !document.querySelector('[aria-label="Stop"]')`)
    check(`${name} stops and shows it`, stopping)
    await until('it to stop', () => evalJs(`!document.querySelector('.strip')`), 15_000)
  }
  if (app.problems.length) check('No console errors', false, [...new Set(app.problems)].join(' | ').slice(0, 300))
} catch (e) {
  console.error(e)
  check('the run finished', false)
} finally {
  c?.close()
  app?.close()
  daemon.kill()
  await sleep(400)
  await model.close()
  removeScratch(root)
}
const failed = results.filter((r) => !r.ok)
console.log(`${results.length - failed.length} of ${results.length} ok`)
process.exit(failed.length ? 1 : 0)
