// A PDF's password asked for and given in the app: a session reads a locked PDF, the
// ask appears beside the chat, a wrong password is answered in words, the right one opens the
// file. The built app in real Electron, a real daemon on a scratch home, a fake model on
// loopback. The password is only the fixture's, and must be in no file afterwards. Run
// `npm run build` first. Exits 1 if anything a person would notice is wrong.
//   node scripts/live-password.mjs <omni-binary> <out-dir>
import { copyFileSync, lstatSync, mkdirSync, readdirSync, readFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { fakeModel } from './lib/fake-model.mjs'
import { openApp, putOnPath } from './lib/live.mjs'
import { answers, connect, removeScratch, scratchHome, scratchRoot, serve, sleep, until } from './lib/scratch.mjs'

const repo = resolve(dirname(fileURLToPath(import.meta.url)), '..')
const [exe, out] = process.argv.slice(2)
if (!exe || !out) {
  console.error('usage: node scripts/live-password.mjs <omni-binary> <out-dir>')
  process.exit(2)
}
mkdirSync(out, { recursive: true })
const PASSWORD = 's3cret' // the fixture's user password, made by omni's pdftest.Encrypted

const results = []
const check = (name, ok, detail = '') => {
  results.push({ name, ok })
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${name}${ok || !detail ? '' : `: ${detail}`}`)
}

const root = scratchRoot('omni-password-')
const model = await fakeModel({ reply: 'Done.' })
const home = scratchHome(root, model.url)
const project = join(root, 'work')
const fakes = join(root, 'bin')
mkdirSync(project)
mkdirSync(fakes)
copyFileSync(join(repo, 'scripts/fixtures/locked.pdf'), join(project, 'locked.pdf'))
putOnPath(fakes, exe)
const daemon = serve(exe, home)
let app
let c
try {
  await until('the daemon', () => answers(home))
  app = await openApp({ root, home, out })
  const { evalJs, press, shot, text, waitFor } = app
  c = await connect(home)
  await waitFor('No sessions yet', 20_000)

  const { session } = await c.call('session.create', { clientMsgId: 'pw-1', path: project, name: 'read-locked' })
  await until('the row', () => evalJs(`[...document.querySelectorAll('.row')].some((r) => r.innerText.includes('read-locked'))`))
  await evalJs(`[...document.querySelectorAll('.row')].find((r) => r.innerText.includes('read-locked')).click()`)
  await until('the session', () => evalJs(`document.querySelector('.slot:not([hidden]) .bar-title')?.innerText === 'read-locked'`))

  model.script.push({ run: 'omni doc read locked.pdf' }, { say: 'It needs a password, and the person was asked.' })
  await app.type('.slot:not([hidden]) .box textarea', 'Read locked.pdf.')
  await press('Enter')
  await waitFor('needs a password to open', 30_000)
  await shot('password-1-ask')

  const form = '.slot:not([hidden]) form.password-ask'
  const field = `${form} input`
  const ask = await evalJs(`(() => { const f = document.querySelector(${JSON.stringify(form)}); const i = f?.querySelector('input'); return f && { label: f.getAttribute('aria-label'), text: f.innerText, type: i.type, auto: i.autocomplete, value: i.value } })()`)
  check('the ask names locked.pdf', !!ask && ask.label === 'Password for locked.pdf' && ask.text.includes('locked.pdf'), JSON.stringify(ask))
  check('the field is a masked password field with autocomplete off', ask?.type === 'password' && ask.auto === 'off', JSON.stringify(ask))
  check('the ask says the agent isn’t told', ask?.text.includes('The agent isn’t told it'))
  check('the password is on no page text', !(await text()).includes(PASSWORD))

  await app.type(field, 'not-the-password')
  await press('Enter')
  await waitFor('Check it and try again', 20_000)
  await shot('password-2-wrong')
  const after = await evalJs(`(() => { const i = document.querySelector(${JSON.stringify(field)}); return i && { type: i.type, invalid: i.getAttribute('aria-invalid'), value: i.value, alert: document.querySelector(${JSON.stringify(`${form} [role=alert]`)})?.innerText } })()`)
  check('a wrong password is answered with the daemon’s sentence, beside the field', !!after && /didn.t open locked\.pdf/.test(after.alert ?? ''), JSON.stringify(after))
  check('and the field stays, marked invalid, and is emptied', after?.type === 'password' && after.invalid === 'true' && after.value === '', JSON.stringify(after))
  check('the daemon still has the ask', (await c.call('document.passwordAsks', { sessionId: session.id })).asks.length === 1)

  await app.type(field, PASSWORD)
  await press('Enter')
  await waitFor('Ask the agent to read it again', 20_000)
  await shot('password-3-opened')
  check('the right password makes the ask go away', !(await evalJs(`!!document.querySelector('form.password-ask')`)))
  check('and the app says to ask the agent to read the file again', (await text()).includes('locked.pdf is open. Ask the agent to read it again.'))
  check('the daemon has no ask left', (await c.call('document.passwordAsks', { sessionId: session.id })).asks.length === 0)
  check('the password is on no page text', !(await text()).includes(PASSWORD))
  check('no console errors', app.problems.length === 0, app.problems.join(' | '))
} catch (e) {
  check('the run finished', false, String(e?.stack ?? e))
} finally {
  c?.close()
  await app?.close?.()
  daemon.kill()
  await sleep(1500) // let Chromium flush what it keeps
  // The scratch root holds the daemon's home, its session log, and the app's own userData
  // and logs. Bytes, not text, so a binary store is searched too.
  const leaks = []
  const walk = (dir) => {
    for (const name of readdirSync(dir)) {
      const path = join(dir, name)
      const st = lstatSync(path, { throwIfNoEntry: false })
      if (!st) continue
      if (st.isDirectory()) walk(path)
      else if (st.isFile()) {
        try {
          if (readFileSync(path).includes(PASSWORD)) leaks.push(path)
        } catch {}
      }
    }
  }
  walk(root)
  check('no file under the scratch home, the app’s userData or logs holds the password', leaks.length === 0, leaks.join(' '))
  await model.close()
  removeScratch(root)
}
process.exit(results.every((r) => r.ok) ? 0 : 1)
