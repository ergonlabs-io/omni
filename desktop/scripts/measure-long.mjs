// How a long session feels, in numbers (§10 of docs/design.md): real Electron, a real daemon
// on a scratch home and a model on loopback. It builds a session of real entries, then
// measures opening it, coming back to it, scrolling it, and typing while a reply streams.
// `npm run build` first. Each run adds a line to docs/measurements.jsonl.
//   node scripts/measure-long.mjs <omni-binary> [--entries=2200] [--only=loaded] [--no-record] [--shots=dir]
// --only=loaded skips opening, switching, and the window's scroll and streaming, and measures
// the session with all of it loaded, which is what a person meets after reading far back.
import { execFileSync } from 'node:child_process'
import { appendFileSync, mkdirSync, writeFileSync } from 'node:fs'
import { arch, totalmem } from 'node:os'
import { join, resolve } from 'node:path'
import { fakeModel } from './lib/fake-model.mjs'
import { openApp, putOnPath } from './lib/live.mjs'
import { buildLongSession, PROSE, REPLY } from './lib/long-session.mjs'
import { answers, connect, removeScratch, scratchHome, scratchRoot, serve, sleep, until } from './lib/scratch.mjs'

const args = process.argv.slice(2)
const flag = (name, fallback) => args.find((a) => a.startsWith(`--${name}=`))?.split('=')[1] ?? fallback
const exe = args.find((a) => !a.startsWith('--'))
const ENTRIES = Number(flag('entries', 2200))
const record = !args.includes('--no-record')
const loadedOnly = flag('only') === 'loaded'
const repo = resolve(import.meta.dirname, '..')

const stats = (values) => {
  const sorted = [...values].sort((a, b) => a - b)
  const at = (p) => sorted[Math.min(sorted.length - 1, Math.floor(p * sorted.length))] ?? 0
  const round = (n) => Math.round(n * 10) / 10
  return { n: sorted.length, p50: round(at(0.5)), p95: round(at(0.95)), max: round(sorted.at(-1) ?? 0) }
}

// Frames and long tasks, recorded in the page until told to stop.
const RECORDER = `(() => {
  const r = (window.__r = { frames: [], long: [], keys: [], on: true })
  let last = performance.now()
  const tick = (t) => { r.frames.push(t - last); last = t; if (r.on) requestAnimationFrame(tick) }
  requestAnimationFrame((t) => { last = t; requestAnimationFrame(tick) })
  r.observer = new PerformanceObserver((l) => { for (const e of l.getEntries()) r.long.push(e.duration) })
  r.observer.observe({ entryTypes: ['longtask'] })
  r.onKey = (e) => { const at = e.timeStamp; requestAnimationFrame(() => setTimeout(() => r.keys.push(performance.now() - at))) }
  document.addEventListener('keydown', r.onKey, true)
})()`
const STOP = `(() => {
  const r = window.__r
  r.on = false
  r.observer.disconnect()
  document.removeEventListener('keydown', r.onKey, true)
  return { frames: r.frames, long: r.long, keys: r.keys }
})()`

const summary = ({ frames, long, keys }) => {
  const total = frames.reduce((a, b) => a + b, 0)
  return {
    fps: Math.round((frames.length / total) * 1000),
    frameMs: stats(frames),
    over33ms: frames.filter((f) => f > 33).length,
    longTasks: long.length,
    longestTaskMs: Math.round(Math.max(0, ...long)),
    ...(keys.length ? { keyToPaintMs: stats(keys) } : {}),
  }
}

const shots = flag('shots')
if (shots) mkdirSync(shots, { recursive: true })
const root = scratchRoot('omni-long-')
const model = await fakeModel({ reply: PROSE })
const home = scratchHome(root, model.url)
const project = join(root, 'work')
const fakes = join(root, 'bin')
mkdirSync(project)
mkdirSync(fakes)
writeFileSync(join(project, 'a.txt'), 'hello\n')
putOnPath(fakes, exe)
const daemon = serve(exe, home)
let app
let code = 0
try {
  await until('the daemon', () => answers(home))
  const c = await connect(home)

  const { session, lastSeq } = await buildLongSession({ c, model, project, entries: ENTRIES })
  await c.call('session.create', { clientMsgId: 'other', path: project, name: 'short-session' })

  app = await openApp({ root, home, out: shots ?? root })
  const { send, evalJs, shot } = app
  await until('the rows', () => evalJs(`document.querySelectorAll('.row').length === 2`), 20_000)
  const clickRow = (name) => `;[...document.querySelectorAll('.row')].find((r) => r.innerText.includes(${JSON.stringify(name)})).click()`

  // Open: from the click to the last entry on screen, at the tail, painted.
  const openMs = await evalJs(`(async () => {
    const t = performance.now()
    ${clickRow('long-session')}
    for (;;) {
      await new Promise((r) => requestAnimationFrame(r))
      const log = document.querySelector('.slot:not([hidden]) .log')
      if (log && log.querySelector('.col').children.length > ${Math.min(50, ENTRIES / 20)} && log.scrollHeight - log.scrollTop - log.clientHeight < 40) break
      if (performance.now() - t > 30000) throw new Error('never reached the tail')
    }
    await new Promise((r) => requestAnimationFrame(() => setTimeout(r)))
    return performance.now() - t
  })()`)
  await sleep(1500)
  let dom, warm, scroll, daemonMs, firstWordMs, stream
  if (!loadedOnly) {
    dom = await evalJs(`({ rows: document.querySelector('.slot:not([hidden]) .col').children.length, nodes: document.querySelectorAll('*').length, heapMB: Math.round(performance.memory.usedJSHeapSize / 1048576) })`)
    await shot('long-tail')

    // Warm: away to another session and back, five times.
    warm = []
    await evalJs(clickRow('short-session'))
    await sleep(500)
    for (let i = 0; i < 5; i++) {
      for (const name of ['long-session', 'short-session']) {
        const ms = await evalJs(`(async () => {
          const t = performance.now()
          ${clickRow(name)}
          await new Promise((r) => requestAnimationFrame(() => setTimeout(r)))
          return performance.now() - t
        })()`)
        if (name === 'long-session') warm.push(ms)
        await sleep(150)
      }
    }
    await evalJs(clickRow('long-session'))
    await sleep(500)

    // Scroll: the whole transcript up, and back down, as a trackpad would.
    const { height, top } = await evalJs(`(() => { const l = document.querySelector('.slot:not([hidden]) .log'); const b = l.getBoundingClientRect(); return { height: l.scrollHeight, top: b.top + 100 } })()`)
    const distance = Math.min(height, 20_000)
    await evalJs(RECORDER)
    await send('Input.synthesizeScrollGesture', { x: 500, y: top, yDistance: distance, speed: 4000, gestureSourceType: 'mouse' })
    await send('Input.synthesizeScrollGesture', { x: 500, y: top, yDistance: -distance, speed: 4000, gestureSourceType: 'mouse' })
    scroll = summary(await evalJs(STOP))
    await evalJs(`(() => { const l = document.querySelector('.slot:not([hidden]) .log'); l.scrollTop = l.scrollHeight })()`)
    await sleep(300)

    console.log(JSON.stringify({ dom, openMs: Math.round(openMs), warmMs: stats(warm), scroll }))

    // Streaming: a long reply at 60 pieces a second, with someone typing throughout. Nothing
    // from the typing is sent.
    model.script.length = 0 // a turn that ended early leaves its replies behind
    model.script.push({ stream: { text: REPLY } })
    const asked = Date.now() // how long until the first word, and how much of that is before the model
    const sent = model.requests.length
    await c.call('session.submit', { sessionId: session.id, clientMsgId: 'stream', input: { content: [{ type: 'text', text: 'Explain all of it, at length.' }] } })
    await until('the model to be asked', () => model.requests.length > sent, 240_000)
    daemonMs = Date.now() - asked
    await until('the reply to start', () => evalJs(`!!document.querySelector('.slot:not([hidden]) .preview')`), 30_000)
    firstWordMs = Date.now() - asked
    await evalJs(`document.querySelector('.slot:not([hidden]) .box textarea').focus()`)
    await evalJs(RECORDER)
    const until8s = Date.now() + 8000
    while (Date.now() < until8s) {
      await app.press('a')
      await sleep(120)
    }
    stream = summary(await evalJs(STOP))
    await shot('long-streaming')
  }

  // What the window was streaming is over before the rest is read, or its pieces would still be
  // arriving under the scroll that follows and the numbers would be about both.
  await until('the reply to end', async () => (await c.call('session.get', { sessionId: session.id })).session.state === 'idle', 120_000)
  await sleep(500)

  // Reading all of it: Home on the transcript until the first entry is there, as a keyboard
  // would, and then the same scroll and the same streaming with all of it loaded.
  const log = `document.querySelector('.slot:not([hidden]) .log')`
  await evalJs(`${log}.focus()`)
  const walked = Date.now()
  let presses = 0
  let first = ''
  for (; presses < 200; presses++) {
    await app.press('Home')
    await until('earlier history', () => evalJs(`!document.querySelector('.slot:not([hidden]) .earlier')?.getAttribute('aria-busy')?.includes('true')`), 60_000)
    await sleep(150)
    if (await evalJs(`!document.querySelector('.slot:not([hidden]) .earlier') && ${log}.scrollTop === 0`)) break
  }
  const historyMs = Date.now() - walked
  first = await evalJs(`${log}.querySelector('.col').children[0]?.innerText ?? ''`)
  const loaded = await evalJs(`({ rows: document.querySelector('.slot:not([hidden]) .col').children.length, nodes: document.querySelectorAll('*').length, heapMB: Math.round(performance.memory.usedJSHeapSize / 1048576) })`)
  console.log(JSON.stringify({ presses, historyMs, loaded, first: first.slice(0, 60) }))
  await shot('long-first')

  const whole = await evalJs(`(() => { const l = ${log}; const b = l.getBoundingClientRect(); return { height: l.scrollHeight, top: b.top + 100 } })()`)
  const far = Math.min(whole.height, 20_000)
  await evalJs(RECORDER)
  await send('Input.synthesizeScrollGesture', { x: 500, y: whole.top, yDistance: -far, speed: 4000, gestureSourceType: 'mouse' })
  await send('Input.synthesizeScrollGesture', { x: 500, y: whole.top, yDistance: far, speed: 4000, gestureSourceType: 'mouse' })
  const loadedScroll = summary(await evalJs(STOP))
  await evalJs(`${log}.scrollTop = ${log}.scrollHeight`)
  await sleep(300)

  model.script.length = 0
  model.script.push({ stream: { text: REPLY } })
  const before = model.requests.length
  await c.call('session.submit', { sessionId: session.id, clientMsgId: 'stream-loaded', input: { content: [{ type: 'text', text: 'Explain all of it again.' }] } })
  await until('the model to be asked', () => model.requests.length > before, 240_000)
  await until('the reply to start', () => evalJs(`!!document.querySelector('.slot:not([hidden]) .preview')`), 30_000)
  await evalJs(`document.querySelector('.slot:not([hidden]) .box textarea').focus()`)
  await evalJs(RECORDER)
  const until8 = Date.now() + 8000
  while (Date.now() < until8) {
    await app.press('a')
    await sleep(120)
  }
  const loadedStream = summary(await evalJs(STOP))
  await shot('long-first-streaming')

  const result = {
    at: new Date().toISOString(),
    kind: 'long-session',
    commit: execFileSync('git', ['rev-parse', '--short', 'HEAD'], { cwd: repo }).toString().trim(),
    arch: arch(),
    memGB: Math.round(totalmem() / 2 ** 30),
    entries: lastSeq,
    ...(loadedOnly ? { only: 'loaded' } : { dom, openMs: Math.round(openMs), warmMs: stats(warm), scroll, daemonMs, firstWordMs, stream }),
    history: { presses, historyMs, dom: loaded, scroll: loadedScroll, stream: loadedStream },
  }
  console.log(JSON.stringify(result, null, 2))
  if (record) appendFileSync(join(repo, 'docs/measurements.jsonl'), `${JSON.stringify(result)}\n`)
  if (app.problems.length) console.error('CONSOLE:\n' + [...new Set(app.problems)].join('\n'))
  c.close()
} catch (e) {
  console.error(e)
  code = 1
} finally {
  app?.close()
  daemon.kill()
  await sleep(500)
  await model.close()
  removeScratch(root)
}
process.exit(code)
