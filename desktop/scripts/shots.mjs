// Screenshots of the UI from fixtures, in headless Chrome with a throwaway profile. Run
// `npm run web` first, or pass a URL. Nothing here reaches a daemon or a model.
//   node scripts/shots.mjs <out-dir> [--url=http://127.0.0.1:5199] [--only=a,b] [--theme=dark|light]
import { spawn } from 'node:child_process'
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'

const CHROME = '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'
const args = process.argv.slice(2)
const flag = (name, fallback) => args.find((a) => a.startsWith(`--${name}=`))?.split('=')[1] ?? fallback
const out = args.find((a) => !a.startsWith('--')) ?? 'shots'
const base = args.find((a) => a.startsWith('--url='))?.slice(6) ?? 'http://127.0.0.1:5199'
const only = flag('only')?.split(',')
const theme = flag('theme', 'dark')
const WIDTH = Number(flag('width', 1280))
const HEIGHT = Number(flag('height', 820))

const sleep = (ms) => new Promise((done) => setTimeout(done, ms))

// name, hash, then an optional step run on the page before the picture.
const SHOTS = [
  ['transcript', 'session=everyday'],
  ['tidy-up', 'session=tidy-up'],
  ['tidy-up-open', 'session=tidy-up', `document.querySelector('.putback-moved').click()`],
  ['tidy-up-changes', 'session=tidy-up', `document.querySelector('.turn-end .tool-row')?.click()`],
  ['schedule-runs', 'screen=schedules&state=runs'],
  ['first-run', 'state=first-run'],
  ['first-run-today', 'state=first-run-today'],
  ['home', 'state=home'],
  ['approval', 'session=approval'],
  ['approval-terminal', 'session=approval-terminal'],
  ['approval-terminal-narrow', 'session=approval-terminal&w=640'],
  ['ask-terminal', 'session=ask-terminal'],
  ['approval-long', 'session=long-command'],
  ['approval-hidden-chars', 'session=invisible'],
  ['approval-plain', 'session=approval-plain'],
  ['approval-renames', 'session=approval-renames'],
  ['approval-unknown', 'session=approval-unknown'],
  ['approval-sites', 'session=approval-sites'],
  ['approval-trash', 'session=approval-trash'],
  ['approval-trash-many', 'session=approval-trash-many'],
  ['approval-schedule', 'session=approval-schedule'],
  ['approval-too-long', 'session=approval-too-long'],
  ['approval-cooldown', 'session=approval-cooldown'],
  ['approval-history', 'session=approval-history'],
  ['approval-tell-why', 'session=approval-renames', `[...document.querySelectorAll('.acts .btn')].find((b) => b.textContent === 'Reject and tell it why').click()`],
  ['mcp-offers', 'session=mcp-sign-in'],
  ['mcp-offer-ask', 'session=mcp-sign-in', `document.querySelector('.mcp-offer .btn').click()`],
  ['mcp-offers-narrow', 'session=mcp-sign-in&w=640'],
  ['ask', 'session=ask'],
  ['ask-unknown', 'session=ask-unknown'],
  ['sampling', 'session=sampling'],
  ['streaming', 'session=streaming'],
  ['long-transcript', 'session=long'],
  ['tool-output', 'session=tool-output', `document.querySelectorAll('.tool-row[aria-expanded="false"]')[0]?.click()`],
  ['earlier-history', 'session=window'],
  ['earlier-loading', 'session=earlier-loading'],
  ['earlier-failed', 'session=earlier-failed'],
  ['failed', 'session=failed'],
  ['failed-local', 'session=fail-local'],
  ['failed-moved', 'session=fail-moved'],
  ['approval-unanswered', 'session=approval-unanswered'],
  ['approval-paused', 'session=approval-paused'],
  ['new-session-folder', 'session=everyday&sheet=new&path=/Users/sam/Library/Mobile%20Documents/Documents/Taxes%202026'],
  ['photos-unseen', 'session=photos-unseen'],
  ['photos-unseen-open', 'session=photos-unseen', `[...document.querySelectorAll('.tool-row')].find((b) => b.textContent.includes('didn’t work')).click()`],
  ['model-menu', 'session=everyday&menu=few', `document.querySelector('.facts .menu-trigger').click()`],
  ['model-menu-many', 'session=everyday&menu=many', `document.querySelector('.facts .menu-trigger').click()`],
  ['model-menu-narrow', 'session=everyday&menu=many&w=640', `document.querySelector('.facts .menu-trigger').click()`],
  ['settings-scrolled', 'state=home&settings=providers', `document.querySelector('.set-body').scrollTo(0, 9999)`],
  ['no-model', 'session=no-model'],
  ['interrupted', 'session=interrupted'],
  ['stopped-turn', 'session=stopped-turn'],
  ['ended', 'session=ended'],
  ['terminal', 'session=terminal'],
  ['wrapped', 'session=wrapped'],
  ['stuck', 'session=stuck'],
  ['wrapped-notes', 'session=wrapped-notes'],
  ['wrapped-notes-open', 'session=wrapped-notes', `document.querySelector('.sandbox-note .link').click()`],
  ['wrapped-stopping', 'session=wrapped-stopping'],
  ['approval-answered', 'session=decided'],
  ['stuck-confirm', 'session=stuck', `document.querySelector('.box.resume .btn.danger').click()`],
  ['reconnecting', 'session=reconnecting'],
  ['diff', 'session=diff-side'],
  ['diff-add', 'session=diff-add'],
  ['diff-huge', 'session=diff-huge'],
  ['palette', 'session=everyday&sheet=palette'],
  ['new-session', 'session=everyday&sheet=new'],
  ['new-session-agents', 'session=everyday&sheet=new&agents=both-linked'],
  ['new-session-agent', 'session=everyday&sheet=new&agents=both-linked&agent=claude'],
  ['new-session-agent-out', 'session=everyday&sheet=new&agents=expired&agent=claude'],
  ['shortcuts', 'session=everyday&sheet=shortcuts'],
  ['disconnected', 'state=unreachable'],
  ['failed-daemon', 'state=failed'],
  ['loading', 'state=connecting'],
  ['plan', 'session=plan'],
  ['skeleton', 'session=loading'],
  ['empty-session', 'session=empty'],
  ['long-title', 'session=long-title'],
  ['no-model-failed', 'session=no-model-failed'],
  ['session-menu', 'session=everyday', `document.querySelector('.menu-trigger').click()`],
  ['first-run-ready', 'state=first-run-model'],
  ['first-run-to-models', 'state=first-run', `document.querySelector('.setup-more').click()`],
  ['first-run-held', 'state=first-run-held'],
  ['first-run-key', 'state=first-run-key'],
  ['first-run-sandbox', 'state=first-run-sandbox'],
  ['session-held', 'session=held'],
  ['settings-general', 'state=home&settings=general'],
  ['settings-notifications', 'state=home&settings=notifications'],
  ['settings-models', 'state=home&settings=models'],
  ['settings-models-linked', 'state=home&settings=models&agents=linked'],
  ['settings-models-signed-out', 'state=home&settings=models&agents=signed-out&models=none'],
  ['settings-models-missing', 'state=home&settings=models&agents=missing&models=locked'],
  ['settings-models-expired', 'state=home&settings=models&agents=expired'],
  ['settings-mcp', 'state=home&settings=mcp'],
  ['settings-project', 'state=home&settings=project'],
  ['settings-mcp-empty', 'state=home&settings=mcp&mcp=none'],
  ['settings-mcp-ask', 'state=home&settings=mcp', `document.querySelector('.mcp-actions .btn:not(.ghost)').click()`],
  ['settings-sandbox', 'state=home&settings=sandbox'],
  ['settings-advanced', 'state=home&settings=mcp'],
  ['gateway-empty', 'state=home&settings=gateways'],
  ['gateway-add', 'state=home&settings=gateways', `document.querySelector('.gw-empty .btn').click()`],
  ['gateway-add-openai', 'state=home&settings=gateways', `document.querySelector('.gw-empty .btn').click(); requestAnimationFrame(() => document.querySelectorAll('.gw-form .seg button')[1].click())`],
  ['gateway-add-helper', 'state=home&settings=gateways', `document.querySelector('.gw-empty .btn').click(); requestAnimationFrame(() => document.querySelectorAll('.gw-form .seg')[1].querySelectorAll('button')[1].click())`],
  ['openrouter-key', 'state=home&settings=providers'],
  ['openrouter-choose', 'state=home&settings=providers&gateways=openrouter-choose'],
  ['openrouter-saved', 'state=home&settings=providers&gateways=openrouter-saved'],
  ['openrouter-refused', 'state=home&settings=providers&gateways=openrouter-choose&test=openrouter-refused', `document.querySelector('.gw-model input').click(); requestAnimationFrame(() => document.querySelector('.gw-quick .btn.primary').click())`],
  ['openrouter-done', 'state=home&settings=providers&gateways=openrouter-choose', `document.querySelector('.gw-model input').click(); requestAnimationFrame(() => document.querySelector('.gw-quick .btn.primary').click())`],
  ['openrouter-no-match', 'state=home&settings=providers&gateways=openrouter-choose', `const box = document.querySelector('.gw-quick input[type=search]'); Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(box, 'zzz'); box.dispatchEvent(new Event('input', { bubbles: true }))`],
  ['openrouter-card', 'state=home&settings=providers&gateways=openrouter-choose', `document.querySelector('.gw-card:not(.gw-quick)').scrollIntoView()`],
  ['new-no-model', 'state=first-run&sheet=new'],
  ['gateway-held', 'state=home&settings=gateways&gateways=held'],
  ['gateway-held-tested', 'state=home&settings=gateways&gateways=held&test=held', `[...document.querySelectorAll('.gw-card .btn')].find((b) => b.textContent === 'Test').click()`],
  ['gateway-needs-key', 'state=home&settings=gateways&gateways=needs-key'],
  ['gateway-ready', 'state=home&settings=gateways&gateways=ready'],
  ['gateway-use-ask', 'state=home&settings=gateways&gateways=ready', `document.querySelector('.gw-card .btn.primary').click()`],
  ['gateway-remove-ask', 'state=home&settings=gateways&gateways=ready', `[...document.querySelectorAll('.gw-card .btn')].find((b) => b.textContent === 'Remove').click()`],
  ['gateway-in-use', 'state=home&settings=gateways&gateways=in-use'],
  ['gateway-local', 'state=home&settings=gateways&gateways=local'],
  ['gateway-locked', 'state=home&settings=gateways&gateways=locked'],
  ['gateway-long', 'state=home&settings=gateways&gateways=long-name'],
  ['gateway-narrow', 'state=home&settings=gateways&gateways=in-use&w=700'],
  ...['ok', 'url', 'key', 'style', 'models', 'cert', 'mtls'].map((t) => [`gateway-test-${t}`, `state=home&settings=gateways&gateways=ready&test=${t}`, `[...document.querySelectorAll('.gw-card .btn')].find((b) => b.textContent === 'Test').click()`]),
  ['gateway-models-note', 'state=home&settings=models&models=gateway'],
  ['settings-narrow', 'state=home&settings=models&w=700'],
  ['first-run-signed-out', 'state=first-run&agents=signed-out'],
  ['attach-chips', 'session=attach-chips'],
  ['attach-refused', 'session=attach-refused'],
  ['attach-sent', 'session=attach-sent'],
  ['attach-only', 'session=attach-only'],
  ['attach-drop', 'session=attach-drop'],
  ['attach-narrow', 'session=attach-refused&w=640'],
  ['peer-parent', 'session=peer-parent'],
  ['peer-child', 'session=peer-child'],
  ['peer-session', 'session=peer-session'],
  ['peer-session-jump', 'session=peer-session', `document.querySelector('.peer-reply').click()`],
  ['peer-gone', 'session=peer-gone'],
  ['peer-waiting', 'session=peer-waiting'],
  ['peer-refused', 'session=peer-refused'],
  ['peer-hostile', 'session=peer-hostile', `document.querySelector('.log').scrollTop = 0`],
  ['peer-narrow', 'session=peer-session&w=640'],
  ['narrow', 'session=approval&w=900'],
  ['narrower', 'session=everyday&w=640'],
  // The browser pane, best at --width=1440 --height=900, where its fixture
  // frames were captured at its page box's size.
  ['browser-empty', 'session=everyday&browser=empty'],
  ['browser-empty-none', 'session=everyday&browser=empty-none'],
  ['browser-starting', 'session=everyday&browser=starting'],
  ['browser-browsing', 'session=everyday&browser=browsing'],
  ['browser-agent-step', 'session=streaming&browser=agent-step'],
  ['browser-approval', 'session=approval&browser=approval'],
  ['browser-taken-over', 'session=everyday&browser=taken-over'],
  ['browser-held-elsewhere', 'session=everyday&browser=held-elsewhere'],
  ['browser-held-left', 'session=everyday&browser=held-left'],
  ['browser-sign-ins', 'session=everyday&browser=sign-ins'],
  ['browser-busy', 'session=everyday&browser=busy'],
  ['browser-refused', 'session=everyday&browser=refused'],
  ['browser-typed-refused', 'session=everyday&browser=typed-refused'],
  ['browser-stopped', 'session=everyday&browser=stopped'],
  ['browser-disconnected', 'session=reconnecting&browser=disconnected'],
  ['browser-narrow', 'session=everyday&browser=browsing&w=900'],
  // The document pane, at the same size. Pages are the worker's own drawing of
  // synthetic documents.
  ['document-transcript', 'session=document'],
  ['document-changed', 'session=document&document=changed'],
  ['document-changed-diff', 'session=document&document=changed', `document.querySelector('.document-scroll').scrollTop = 1e6`],
  ['document-deck', 'session=document&document=deck'],
  ['document-new', 'session=document&document=new'],
  ['document-workbook', 'session=document&document=workbook'],
  ['document-checking', 'session=document&document=checking'],
  ['document-refused', 'session=document&document=refused'],
  ['document-disconnected', 'session=document&document=offline'],
  ['document-none', 'session=everyday&document=none'],
  ['document-narrow', 'session=document&document=changed&w=900'],
  // A PDF: the worker's pages, hidden text boxed where it sits, then the list under
  // them, one page enlarged, and the worker's no.
  ['document-pdf', 'session=document&document=pdf'],
  ['document-pdf-marks', 'session=document&document=pdf', `document.querySelector('.document-marklist').scrollIntoView({ block: 'center' })`],
  ['document-pdf-zoom', 'session=document&document=pdf', `document.querySelector('.document-page-btn').click()`],
  ['document-pdf-refused', 'session=document&document=pdf-refused'],
]

const profile = mkdtempSync(join(tmpdir(), 'omni-shots-'))
const chrome = spawn(CHROME, ['--headless=new', '--remote-debugging-port=0', `--user-data-dir=${profile}`, '--hide-scrollbars', '--force-color-profile=srgb', 'about:blank'], { stdio: 'ignore' })
const portFile = join(profile, 'DevToolsActivePort')
for (let i = 0; i < 400 && !existsSync(portFile); i++) await sleep(100)
await sleep(200)
const port = readFileSync(portFile, 'utf8').split('\n')[0]
const page = (await (await fetch(`http://127.0.0.1:${port}/json`)).json()).find((t) => t.type === 'page')
const ws = new WebSocket(page.webSocketDebuggerUrl)
await new Promise((done, fail) => ((ws.onopen = done), (ws.onerror = fail)))

let next = 1
const waiting = new Map()
const problems = []
ws.onmessage = (e) => {
  const m = JSON.parse(e.data)
  if (m.method === 'Runtime.exceptionThrown') problems.push(m.params.exceptionDetails.exception?.description ?? m.params.exceptionDetails.text)
  if (m.method === 'Runtime.consoleAPICalled' && m.params.type === 'error') problems.push(m.params.args.map((a) => a.value ?? a.description).join(' '))
  const w = waiting.get(m.id)
  if (!w) return
  waiting.delete(m.id)
  m.error ? w.reject(new Error(m.error.message)) : w.resolve(m.result)
}
const send = (method, params = {}) =>
  new Promise((resolve, reject) => {
    const id = next++
    waiting.set(id, { resolve, reject })
    ws.send(JSON.stringify({ id, method, params }))
  })

await send('Runtime.enable')
await send('Page.enable')
mkdirSync(out, { recursive: true })

for (const [name, hash, step] of SHOTS) {
  if (only && !only.includes(name)) continue
  const w = Number(/(?:^|&)w=(\d+)/.exec(hash)?.[1] ?? WIDTH)
  await send('Emulation.setDeviceMetricsOverride', { width: w, height: HEIGHT, deviceScaleFactor: 2, mobile: false })
  await send('Emulation.setEmulatedMedia', { features: [{ name: 'prefers-color-scheme', value: theme }] })
  await send('Page.navigate', { url: 'about:blank' })
  await send('Page.navigate', { url: `${base}/#${hash}&theme=${theme}` })
  await sleep(700)
  if (step) {
    await send('Runtime.evaluate', { expression: step })
    await sleep(250)
  }
  await send('Runtime.evaluate', { expression: `document.fonts.ready` , awaitPromise: true })
  const shot = await send('Page.captureScreenshot', { format: 'png' })
  writeFileSync(join(out, `${name}.png`), Buffer.from(shot.data, 'base64'))
  // A pane opened for one picture stays out of the next.
  await send('Runtime.evaluate', { expression: `localStorage.removeItem('omni.browser'); localStorage.removeItem('omni.document')` })
  console.log(name)
}

ws.close()
chrome.kill()
await sleep(200)
rmSync(profile, { recursive: true, force: true })
if (problems.length) {
  console.error([...new Set(problems)].join('\n'))
  process.exit(1)
}
