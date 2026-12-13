// The whole install, from the dmg, on a scratch OMNI_HOME and a fake model on loopback:
// npm run package, then npm run verify:install. It exits nonzero if any check fails.
import { execFileSync } from 'node:child_process'
import { chmodSync, copyFileSync, mkdirSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { App, builtDmg, install, processCommand, processEnv } from './lib/app.mjs'
import { fakeModel } from './lib/fake-model.mjs'
import { answers, connect, pidsOf, removeScratch, scratchHome, scratchRoot, serve, sleep, until } from './lib/scratch.mjs'

const listed = (window) => window.eval(`[...document.querySelectorAll('.group-name')].some((n) => n.innerText === 'work')`)

const CRASH_MS = 30_000 // src/main/startup.ts
const RETRY_MS = 30_000 // src/main/keepCurrent.ts
// A daemon finishes unpacking its bundles before it exits, which on a fresh start can
// take longer than a check's usual wait. omni and the app give it this long.
const STOP_MS = 30_000 // src/main/refresh.ts

// A daemon of an earlier version, built from the same omni checkout that package.mjs uses.
const omniSrc = resolve(dirname(fileURLToPath(import.meta.url)), '..', process.env.OMNI_SRC ?? '../omni')
const olderDaemon = (into) => {
  mkdirSync(into, { recursive: true })
  execFileSync('go', ['build', '-ldflags', '-X main.version=0.0.9', '-o', join(into, 'omni'), './cmd/omni'], {
    cwd: omniSrc,
    env: { ...process.env, CGO_ENABLED: '0' },
  })
  return join(into, 'omni')
}

let failures = 0
function check(what, ok, detail = '') {
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${what}${ok || !detail ? '' : `: ${detail}`}`)
  if (!ok) failures++
}
const part = (title) => console.log(`\n== ${title}`)

const model = await fakeModel()
const root = scratchRoot()
const shots = process.env.VERIFY_SHOTS

try {
  const home = scratchHome(root, model.url)
  const folder = join(root, 'work')
  mkdirSync(folder)
  execFileSync('git', ['init', '-q'], { cwd: folder })
  writeFileSync(join(folder, 'README'), 'scratch\n')

  const daemons = () => pidsOf(`${root}.*omni serve`)
  // A pid read a moment ago may be gone by now, and then it is not the bundled one.
  const bundled = (pid) => {
    try {
      return pid !== undefined && processCommand(pid).includes('omni.app/Contents/Resources/bin/omni serve')
    } catch {
      return false
    }
  }
  const shot = async (window, name) => {
    if (shots) writeFileSync(join(shots, `${name}.png`), await window.screenshot())
  }

  part('a fresh install')
  const appPath = install(builtDmg(), root)
  const app = new App(appPath, home, join(root, 'data'))
  let window = await app.open()
  await until('the daemon', () => answers(home))
  const [daemon, ...others] = daemons()
  check('started one daemon', daemon !== undefined && others.length === 0, String(daemons()))
  check('it is the bundled one', bundled(daemon), processCommand(daemon))
  check('it gets the login shell PATH, not only launchd’s', processEnv(daemon).includes('PATH=') && !/PATH=\/usr\/bin:\/bin:\/usr\/sbin:\/sbin( |$)/.test(processEnv(daemon)))
  check('it has no Electron settings', !processEnv(daemon).includes('ELECTRON_'))
  check('starting it made no model call', model.requests.length === 0)

  part('the page is held to its content policy')
  check('the page is served from the app’s own scheme', (await window.eval('location.href')) === 'app://omni/index.html', await window.eval('location.href'))
  check('the built page carries the policy as a <meta>', ((await window.eval(`document.querySelector('meta[http-equiv="Content-Security-Policy"]')?.content ?? ''`)) ?? '').includes("script-src 'self'"))
  // An inline script, as injected markup would be: the policy refuses it and says so.
  const violation = await window.eval(`new Promise((done) => {
    document.addEventListener('securitypolicyviolation', (e) => done({ directive: e.effectiveDirective, disposition: e.disposition }), { once: true })
    const s = document.createElement('script')
    s.textContent = 'window.__inlineRan = true'
    document.head.append(s)
    setTimeout(() => done({ ran: window.__inlineRan === true }), 2000)
  })`)
  check('an inline script is refused, and reported as a violation', violation.directive === 'script-src-elem' && violation.disposition === 'enforce', JSON.stringify(violation))
  check('and it never ran', (await window.eval('window.__inlineRan === true')) === false)
  const reach = await window.eval(`fetch('file:///etc/hosts').then(() => 'read', () => 'refused')`)
  check('the page can’t read a file:// URL', reach === 'refused', reach)
  const camera = await window.eval(`navigator.mediaDevices.getUserMedia({ video: true }).then(() => 'granted', (e) => e.name)`)
  check('a permission request is refused without asking', camera === 'NotAllowedError', camera)

  part('a real turn through the window')
  const client = await connect(home)
  await client.call('session.create', { clientMsgId: 'seed', path: folder })
  client.close()
  await window.waitFor('New session')
  await window.click('New session')
  await window.waitFor('Create')
  await window.type('.sheet.new textarea', 'say hello')
  await window.click('Create')
  await window.waitFor('hello from the fake model')
  check('the reply reached the window', true)
  check('it took one model call', model.requests.length === 1, String(model.requests.length))

  part('a command')
  model.script.push({ run: 'git --version > ran.txt' }, { say: 'the command ran' })
  const ask = async (text) => {
    await window.type('.box textarea', text)
    await window.press('Enter')
  }
  await ask('run it')
  await until('the approval or the reply', async () => /Allow|the command ran/.test(await window.text()))
  if (!(await window.text()).includes('the command ran')) {
    await shot(window, 'approval')
    await window.click(await window.eval(`[...document.querySelectorAll('button')].find((b) => b.innerText.startsWith('Allow')).innerText.trim()`))
  }
  await window.waitFor('the command ran')
  check('the bundled daemon ran it in its sandbox', readFileSync(join(folder, 'ran.txt'), 'utf8').startsWith('git version'))

  part('quitting the app')
  await app.quit()
  check('the daemon keeps running', daemons().length === 1 && daemons()[0] === daemon, String(daemons()))
  window = await app.open()
  await window.waitFor('New session')
  check('opening it again uses that daemon', daemons().length === 1 && daemons()[0] === daemon, String(daemons()))

  part('a daemon that died in the middle of a turn')
  const openSession = () => window.eval(`document.querySelector('.row')?.click()`)
  await until('a session in the list', async () => {
    await openSession()
    return (await window.text()).includes('the command ran')
  })
  model.script.push({ hang: true })
  const before = model.requests.length
  await ask('this one gets cut off')
  await until('the turn to reach the model', () => model.requests.length === before + 1)
  await app.quit()
  process.kill(daemon, 'SIGKILL')
  await until('the daemon to die', () => daemons().length === 0)
  window = await app.open()
  await until('the daemon', () => answers(home))
  await sleep(3000)
  check('a new start makes no model call', model.requests.length === before + 1, `${model.requests.length - before - 1} extra`)
  check('and it is bundled', daemons().length === 1 && bundled(daemons()[0]), String(daemons()))
  await until('the stopped turn', async () => {
    await openSession()
    return (await window.text()).includes('Continue')
  })
  await shot(window, 'stopped-turn')
  model.script.push({ say: 'carried on when asked' })
  await window.click('Continue')
  await window.waitFor('carried on when asked')
  check('Continue spends only when pressed', model.requests.length === before + 2, String(model.requests.length - before))

  part('a daemon that keeps dying')
  const startedAt = Date.now()
  process.kill(daemons()[0], 'SIGKILL')
  await window.waitFor('couldn’t start')
  check('stops restarting it and says so', daemons().length === 0, String(daemons()))
  await shot(window, 'kept-dying')
  await window.click('Try again')
  await until('a new daemon', () => daemons().length === 1)
  await window.waitFor('carried on when asked')
  check('Try again brings it back', bundled(daemons()[0]))

  part('a daemon that stops much later')
  await sleep(Math.max(0, CRASH_MS + 1000 - (Date.now() - startedAt)))
  const running = daemons()[0]
  process.kill(running, 'SIGKILL')
  await until('a new daemon', () => daemons().length === 1 && daemons()[0] !== running)
  await until('it to answer', () => answers(home))
  check('comes back by itself', bundled(daemons()[0]))
  await window.waitFor('carried on when asked')
  check('and the window reconnects', !(await window.text()).includes('couldn’t start'))

  part('a daemon the user started')
  await app.quit()
  process.kill(daemons()[0], 'SIGTERM')
  await until('the daemon to stop', () => daemons().length === 0, STOP_MS)
  const theirs = join(root, 'their-omni')
  mkdirSync(theirs)
  copyFileSync(join(appPath, 'Contents/Resources/bin/omni'), join(theirs, 'omni'))
  const user = serve(join(theirs, 'omni'), home)
  await until('their daemon', () => answers(home))
  window = await app.open()
  await until('the session list', async () => (await listed(window)))
  check('the app uses it, and starts nothing', daemons().length === 1 && daemons()[0] === user.pid, String(daemons()))
  await app.quit()
  check('and leaves it running when it quits', daemons()[0] === user.pid, String(daemons()))

  part('a daemon that holds the lock and does not answer')
  process.kill(user.pid, 'SIGSTOP')
  window = await app.open()
  await window.waitFor('isn’t answering', 30_000)
  await shot(window, 'stuck')
  check('names the process', (await window.text()).includes(`pid ${user.pid}`))
  check('touches nothing', daemons().length === 1 && daemons()[0] === user.pid, String(daemons()))
  process.kill(user.pid, 'SIGCONT')
  await until('the session list', () => listed(window))
  await until('the screen to clear', async () => !(await window.text()).includes('isn’t answering'))
  check('picks it up once it answers', true)
  await app.quit()
  user.kill('SIGTERM')
  await until('their daemon to stop', () => daemons().length === 0, STOP_MS)

  part('a daemon that cannot start')
  const sock = join(home, 'run/daemon.sock')
  writeFileSync(sock, 'not a socket')
  window = await app.open()
  await window.waitFor('couldn’t start')
  check('the app shows the daemon’s reason', (await window.text()).includes('is not a socket'))
  await shot(window, 'failed')
  rmSync(sock)
  await window.click('Try again')
  await until('the session list', async () => (await listed(window)) && !(await window.text()).includes('couldn’t start'))
  check('Try again repairs it once the cause is gone', daemons().length === 1)
  await app.quit()
  process.kill(daemons()[0], 'SIGTERM')
  await until('the daemon to stop', () => daemons().length === 0, STOP_MS)

  part('a damaged install')
  const binary = join(appPath, 'Contents/Resources/bin/omni')
  chmodSync(binary, 0o000)
  window = await app.open()
  await window.waitFor('damaged')
  await shot(window, 'damaged')
  check('says so, and starts nothing', daemons().length === 0, String(daemons()))
  chmodSync(binary, 0o755)
  await window.click('Try again')
  await until('the session list', async () => (await listed(window)) && !(await window.text()).includes('damaged'))
  check('Try again works once it is whole', daemons().length === 1)
  await app.quit()
  process.kill(daemons()[0], 'SIGTERM')
  await until('the daemon to stop', () => daemons().length === 0, STOP_MS)

  part('a daemon left running by an earlier version of the app')
  // The path has the shape an installed app's daemon has, which is how the app knows it
  // started this one itself.
  const earlier = olderDaemon(join(root, 'earlier/omni.app/Contents/Resources/bin'))
  const left = serve(earlier, home)
  await until('the earlier daemon', () => answers(home))
  window = await app.open()
  await until('it to be replaced', () => daemons().length === 1 && daemons()[0] !== left.pid && bundled(daemons()[0]), 30_000)
  check('replaced by the bundled one', bundled(daemons()[0]), String(daemons()))
  await until('the session list', async () => listed(window))
  check('and the sessions are still there', true)
  await app.quit()
  process.kill(daemons()[0], 'SIGTERM')
  await until('the daemon to stop', () => daemons().length === 0, STOP_MS)

  part('an earlier daemon that is in the middle of a turn')
  const busy = serve(earlier, home)
  await until('the earlier daemon', () => answers(home))
  model.script.push({ hang: true })
  const hung = model.requests.length
  const talk = await connect(home)
  const made = await talk.call('session.create', { clientMsgId: 'hung', path: folder, input: { content: [{ type: 'text', text: 'this one hangs' }] } })
  await until('the turn to reach the model', () => model.requests.length === hung + 1)
  window = await app.open()
  await until('the session list', async () => listed(window))
  await sleep(3000)
  check('is left alone while it works', daemons().length === 1 && daemons()[0] === busy.pid, String(daemons()))
  check('and the window works', (await window.text()).includes('work'))
  await talk.call('session.interrupt', { clientMsgId: 'free', sessionId: made.session.id })
  talk.close()
  await until('the replacement once nothing is working', () => daemons().length === 1 && daemons()[0] !== busy.pid && bundled(daemons()[0]), RETRY_MS + 20_000)
  check('it is replaced when it finishes', bundled(daemons()[0]), String(daemons()))
  await app.quit()
  process.kill(daemons()[0], 'SIGTERM')
  await until('the daemon to stop', () => daemons().length === 0, STOP_MS)

  part('an earlier daemon the user started')
  const mine = serve(olderDaemon(join(root, 'mine')), home)
  await until('their daemon', () => answers(home))
  // The app asks on screen whether to restart it. This checks what happens when nobody
  // answers, so a press of Restart here is a real yes and fails the check.
  console.log('     the app asks to restart this daemon: leave the question unanswered')
  window = await app.open()
  await until('the session list', async () => listed(window))
  await sleep(3000)
  check('the app leaves it running', daemons().length === 1 && daemons()[0] === mine.pid, String(daemons()))
  await shot(window, 'older-daemon-kept')
  await app.quit()
  mine.kill('SIGTERM')
  await until('their daemon to stop', () => daemons().length === 0, STOP_MS)

  part('a machine that has never run omni')
  const fresh = join(root, 'fresh')
  const firstRun = new App(appPath, fresh, join(root, 'data2'))
  window = await firstRun.open()
  await until('the daemon', () => answers(fresh))
  await window.waitFor('No sessions yet')
  check('a home that doesn’t exist yet gets made', statSync(fresh).mode % 0o1000 === 0o700)
  // No model is configured and the app has nowhere to set one yet, so this is the
  // reason it has to show. With no provider there's nothing here to call.
  const blank = await connect(fresh)
  await blank.call('session.create', { clientMsgId: 'first', path: folder, input: { content: [{ type: 'text', text: 'hello' }] } })
  blank.close()
  await until('the session', async () => {
    await window.eval(`document.querySelector('.row')?.click()`)
    return (await window.text()).includes('no model')
  })
  check('a turn with no model configured says why', true)
  await shot(window, 'first-run')
  await firstRun.quit()
} catch (error) {
  failures++
  console.log(`FAIL ${error.message}`)
} finally {
  await model.close()
  removeScratch(root)
}

console.log(failures ? `\n${failures} failed` : '\nall passed')
process.exit(failures ? 1 : 0)
