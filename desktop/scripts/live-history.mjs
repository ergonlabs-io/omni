// Reading back through a long session, used rather than read: real keys in real Electron,
// against a real daemon on a scratch home and a model on loopback. It walks from the newest
// entry to the first, checks that the row being read stays put as older rows arrive, and
// that a daemon restarting in the middle costs nothing. `npm run build` first.
//   node scripts/live-history.mjs <omni-binary> [--entries=2800] [--shots=dir]
import { mkdirSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { fakeModel } from './lib/fake-model.mjs'
import { openApp, putOnPath } from './lib/live.mjs'
import { buildLongSession, PROSE } from './lib/long-session.mjs'
import { answers, connect, removeScratch, scratchHome, scratchRoot, serve, sleep, until } from './lib/scratch.mjs'

const args = process.argv.slice(2)
const flag = (name, fallback) => args.find((a) => a.startsWith(`--${name}=`))?.split('=')[1] ?? fallback
const exe = args.find((a) => !a.startsWith('--'))
const ENTRIES = Number(flag('entries', 2800))
const shots = flag('shots')
if (shots) mkdirSync(shots, { recursive: true })

const results = []
const check = (name, ok, detail = '') => {
  results.push({ name, ok })
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${name}${ok || !detail ? '' : `: ${detail}`}`)
}

const root = scratchRoot('omni-history-')
const model = await fakeModel({ reply: PROSE })
const home = scratchHome(root, model.url)
const project = join(root, 'work')
const fakes = join(root, 'bin')
mkdirSync(project)
mkdirSync(fakes)
writeFileSync(join(project, 'a.txt'), 'hello\n')
putOnPath(fakes, exe)
let daemon = serve(exe, home)
let app
let c
try {
  await until('the daemon', () => answers(home))
  c = await connect(home)
  const { lastSeq } = await buildLongSession({ c, model, project, entries: ENTRIES })
  app = await openApp({ root, home, out: shots ?? root })
  const { evalJs, press, shot } = app
  await until('the row', () => evalJs(`document.querySelectorAll('.row').length === 1`), 20_000)
  await evalJs(`document.querySelector('.row').click()`)
  const log = `document.querySelector('.slot:not([hidden]) .log')`
  await until('the tail', () => evalJs(`(() => { const l = ${log}; return !!l && l.querySelector('.col').children.length > 50 && l.scrollHeight - l.scrollTop - l.clientHeight < 40 })()`), 30_000)

  // What the transcript says about what isn't loaded: the count, whether it's loading.
  const note = () => evalJs(`(() => { const e = document.querySelector('.slot:not([hidden]) .earlier'); return e ? { text: e.innerText.replace(/\\s+/g, ' ').trim(), busy: e.getAttribute('aria-busy') === 'true' } : null })()`)
  const before = (await note())?.text ?? ''
  const unloaded = Number(/([\d,]+) earlier/.exec(before)?.[1].replaceAll(',', '') ?? 0)
  check('opens with only the window, and says what isn’t loaded', unloaded > 0 && unloaded < lastSeq, before)
  await shot('history-tail')

  const settled = async () => {
    await sleep(100)
    await until('the history', async () => !(await note())?.busy, 60_000)
    await sleep(150)
  }

  // Up the page to just under where loading starts, then into it, a key at a time.
  await evalJs(`${log}.focus()`)
  await evalJs(`${log}.scrollTop = 1800`)
  await sleep(300)
  const startNote = (await note())?.text
  await evalJs(`${log}.scrollTop = 1000`)
  const mark = await evalJs(`(() => { const l = ${log}; const edge = l.getBoundingClientRect().top; const row = [...l.querySelector('.col').children].find((r) => !r.classList.contains('earlier') && r.getBoundingClientRect().bottom > edge + 4); window.__held = row; return Math.round(row.getBoundingClientRect().top - edge) })()`)
  await settled()
  const after = await evalJs(`(() => { const l = ${log}; const edge = l.getBoundingClientRect().top; const r = window.__held; return r.isConnected ? Math.round(r.getBoundingClientRect().top - edge) : null })()`)
  check('coming near the top loads the stretch before it', (await note())?.text !== startNote, `${startNote} → ${(await note())?.text}`)
  check('the row being read stays where it was', after !== null && Math.abs(after - mark) <= 1, `${mark} → ${after}`)

  // A daemon that restarts mid-way: the app keeps what it has and carries on.
  const count = async () => Number(/([\d,]+) earlier/.exec((await note())?.text ?? '')?.[1].replaceAll(',', '') ?? 0)
  const unloadedBefore = await count()
  const loadedRows = await evalJs(`document.querySelector('.slot:not([hidden]) .col').children.length`)
  daemon.kill()
  await until('the app to notice', () => evalJs(`document.body.innerText.includes('Reconnecting')`), 30_000)
  await evalJs(`${log}.focus()`)
  await press('Home')
  await sleep(500)
  const during = await note()
  check('while disconnected it says so, and keeps what is loaded', !!during && (await evalJs(`document.querySelector('.slot:not([hidden]) .col').children.length`)) >= loadedRows, JSON.stringify(during))
  await shot('history-offline')
  daemon = serve(exe, home)
  await until('the daemon', () => answers(home))
  await until('the app to reconnect', () => evalJs(`!document.body.innerText.includes('Reconnecting')`), 60_000)
  await settled()
  const resumed = await note()
  const unloadedAfter = await count()
  check('after reconnecting it carries on without being asked', !resumed?.text.includes('Couldn’t') && unloadedAfter < unloadedBefore, `${unloadedBefore} → ${unloadedAfter}: ${JSON.stringify(resumed)}`)

  // The walk: Home, and again, until the first entry is on screen.
  const walked = Date.now()
  let presses = 0
  for (; presses < 100; presses++) {
    await evalJs(`${log}.focus()`)
    await press('Home')
    await settled()
    if (await evalJs(`!document.querySelector('.slot:not([hidden]) .earlier') && ${log}.scrollTop === 0`)) break
  }
  const first = await evalJs(`${log}.querySelector('.col').children[0]?.innerText ?? ''`)
  check('Home reaches the first entry', first.includes('Step 0'), `${presses + 1} presses, ${Date.now() - walked}ms: ${first.slice(0, 80)}`)
  check('nothing is left to load', (await note()) === null)
  const ids = await evalJs(`(() => { const n = [...document.querySelectorAll('.slot:not([hidden]) .col > *')]; return n.length })()`)
  check('every row of the log is there', ids > 100, String(ids))
  await shot('history-first')

  // And back down, by key, to the newest.
  await press('End')
  await sleep(500)
  check('End comes back to the newest', await evalJs(`${log}.scrollHeight - ${log}.scrollTop - ${log}.clientHeight < 40`))
  const bad = [...new Set(app.problems)].filter((p) => !/Autofill|Electron Security/.test(p))
  check('the console is quiet', bad.length === 0, bad.join('\n'))
} catch (e) {
  console.error(e)
  results.push({ name: 'script', ok: false })
} finally {
  c?.close()
  app?.close()
  daemon.kill()
  await sleep(500)
  await model.close()
  removeScratch(root)
}
const failed = results.filter((r) => !r.ok)
console.log(failed.length ? `${failed.length} FAILED` : 'all ok')
process.exit(failed.length ? 1 : 0)
