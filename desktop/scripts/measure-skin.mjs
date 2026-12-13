// Does a skin cost anything on a long transcript? The same checks as measure-long.mjs, on
// the same kind of session (real Electron, real daemon on a scratch home, a model on
// loopback): scroll the whole transcript, and type while a reply streams, once with no skin
// and once with each skin (the Christmas one drifts its pattern, which is the busiest).
// `npm run build` first. Each run adds a line to docs/measurements.jsonl.
//   node scripts/measure-skin.mjs <omni-binary> [--entries=1500] [--only=none,arcade] [--no-record]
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
const ENTRIES = Number(flag('entries', 1500))
const record = !args.includes('--no-record')
const repo = resolve(import.meta.dirname, '..')

const stats = (values) => {
  const sorted = [...values].sort((a, b) => a - b)
  const at = (p) => sorted[Math.min(sorted.length - 1, Math.floor(p * sorted.length))] ?? 0
  const round = (n) => Math.round(n * 10) / 10
  return { n: sorted.length, p50: round(at(0.5)), p95: round(at(0.95)), max: round(sorted.at(-1) ?? 0) }
}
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
const STOP = `(() => { const r = window.__r; r.on = false; r.observer.disconnect(); document.removeEventListener('keydown', r.onKey, true); return { frames: r.frames, long: r.long, keys: r.keys } })()`
const summary = ({ frames, long, keys }) => {
  const total = frames.reduce((a, b) => a + b, 0)
  return { fps: Math.round((frames.length / total) * 1000), frameMs: stats(frames), over33ms: frames.filter((f) => f > 33).length, longTasks: long.length, ...(keys.length ? { keyToPaintMs: stats(keys) } : {}) }
}

const only = flag('only')?.split(',')
const CASES = [['none', null, null], ['arcade', 'arcade', 'terminal'], ['christmas', 'christmas', 'dark'], ['halloween', 'halloween', 'dark'], ['diwali', 'diwali', 'dark']].filter(([n]) => !only || only.includes(n))

const root = scratchRoot('omni-skin-')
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
  const { session } = await buildLongSession({ c, model, project, entries: ENTRIES })
  app = await openApp({ root, home, out: root })
  const { send, evalJs } = app
  const results = {}
  for (const [name, skin, base] of CASES) {
    await evalJs(`(() => { localStorage.clear(); ${skin ? `localStorage.setItem('omni.skin', '"${skin}"'); localStorage.setItem('omni.skinBase', '"${base}"');` : `localStorage.setItem('omni.theme', '"dark"');`} location.reload() })()`)
    await sleep(1500)
    await until('the row', () => evalJs(`document.querySelectorAll('.row').length >= 1`), 20_000)
    const skinOn = await evalJs(`document.documentElement.dataset.skin ?? null`)
    if (skinOn !== skin) throw new Error(`skin ${skin} did not apply (${skinOn})`)
    await evalJs(`document.querySelector('.row').click()`)
    await until('the tail', () => evalJs(`(() => { const l = document.querySelector('.slot:not([hidden]) .log'); return !!l && l.querySelector('.col').children.length > 30 && l.scrollHeight - l.scrollTop - l.clientHeight < 40 })()`), 30_000)
    await sleep(1000)
    const { height, top } = await evalJs(`(() => { const l = document.querySelector('.slot:not([hidden]) .log'); const b = l.getBoundingClientRect(); return { height: l.scrollHeight, top: b.top + 100 } })()`)
    const distance = Math.min(height, 20_000)
    await evalJs(RECORDER)
    await send('Input.synthesizeScrollGesture', { x: 500, y: top, yDistance: distance, speed: 4000, gestureSourceType: 'mouse' })
    await send('Input.synthesizeScrollGesture', { x: 500, y: top, yDistance: -distance, speed: 4000, gestureSourceType: 'mouse' })
    const scroll = summary(await evalJs(STOP))
    await evalJs(`(() => { const l = document.querySelector('.slot:not([hidden]) .log'); l.scrollTop = l.scrollHeight })()`)
    await sleep(300)

    model.script.length = 0
    model.script.push({ stream: { text: REPLY } })
    const before = model.requests.length
    await c.call('session.submit', { sessionId: session.id, clientMsgId: `stream-${name}`, input: { content: [{ type: 'text', text: 'Explain all of it, at length.' }] } })
    await until('the model', () => model.requests.length > before, 120_000)
    await until('the reply', () => evalJs(`!!document.querySelector('.slot:not([hidden]) .preview')`), 30_000)
    await evalJs(`document.querySelector('.slot:not([hidden]) .box textarea').focus()`)
    await evalJs(RECORDER)
    const end = Date.now() + 6000
    while (Date.now() < end) {
      await app.press('a')
      await sleep(120)
    }
    const stream = summary(await evalJs(STOP))
    await until('the reply to end', async () => (await c.call('session.get', { sessionId: session.id })).session.state === 'idle', 120_000)
    await sleep(500)
    results[name] = { scroll, stream }
    console.log(name, JSON.stringify({ scrollP95: scroll.frameMs.p95, scrollOver33: scroll.over33ms, keyP50: stream.keyToPaintMs?.p50, keyP95: stream.keyToPaintMs?.p95, streamFps: stream.fps }))
  }
  const result = { at: new Date().toISOString(), kind: 'skin-cost', commit: execFileSync('git', ['rev-parse', '--short', 'HEAD'], { cwd: repo }).toString().trim() + '+look', arch: arch(), memGB: Math.round(totalmem() / 2 ** 30), entries: ENTRIES, results }
  if (record) appendFileSync(join(repo, 'docs/measurements.jsonl'), `${JSON.stringify(result)}\n`)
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
