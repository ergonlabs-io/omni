// Quitting the built app in real Electron, on a scratch home with a fake model on loopback:
// idle, with a session working, and with an ask waiting. Each must end the process on its
// own, by omni > Quit (Cmd-Q through System Events) and by SIGTERM. macOS only; the
// terminal running it needs Accessibility. `npm run build` first.
//   node scripts/live-quit.mjs <omni-binary>
import { execFileSync } from 'node:child_process'
import { mkdirSync } from 'node:fs'
import { join } from 'node:path'
import { fakeModel } from './lib/fake-model.mjs'
import { openApp, putOnPath } from './lib/live.mjs'
import { answers, connect, removeScratch, scratchHome, scratchRoot, serve, sleep, until } from './lib/scratch.mjs'

const exe = process.argv[2]
if (process.platform !== 'darwin' || !exe) {
  console.error('usage: node scripts/live-quit.mjs <omni-binary> (macOS)')
  process.exit(2)
}
const alive = (pid) => {
  try {
    process.kill(pid, 0)
    return true
  } catch {
    return false
  }
}
const osa = (script) => execFileSync('/usr/bin/osascript', ['-e', script]).toString().trim()
const proc = (pid) => `first application process whose unix id is ${pid}`
let failed = 0
const check = (name, ok, detail = '') => {
  if (!ok) failed++
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${name}${ok || !detail ? '' : `: ${detail}`}`)
}

for (const how of (process.env.HOWS ?? 'cmd-q,sigterm').split(',')) {
  for (const state of (process.env.STATES ?? 'idle,working,asking').split(',')) {
    const root = scratchRoot('omni-quit-')
    const model = await fakeModel({ reply: 'Done.' })
    const home = scratchHome(root, model.url)
    const project = join(root, 'work')
    const fakes = join(root, 'bin')
    mkdirSync(project)
    mkdirSync(fakes)
    putOnPath(fakes, exe)
    const daemon = serve(exe, home)
    let app
    let pid
    try {
      await until('the daemon', () => answers(home))
      app = await openApp({ root, home, out: root })
      const c = await connect(home)
      await app.waitFor('No sessions yet', 20_000)
      if (state !== 'idle') {
        model.script.push(state === 'working' ? { hang: true } : { run: { command: 'echo hi', escalate: 'full', justification: 'a quit check' } })
        const { session } = await c.call('session.create', { clientMsgId: 'q', path: project, name: 'quit-check' })
        await c.call('session.submit', { sessionId: session.id, clientMsgId: 'q1', input: { content: [{ type: 'text', text: 'go' }] } })
        await until(state === 'working' ? 'a turn open' : 'an ask', async () => {
          const r = await c.call('session.get', { sessionId: session.id })
          return state === 'working' ? r.session.state === 'running' : r.session.state === 'requires_action'
        }, 20_000)
        await sleep(1500) // the app's watcher sees it
      }
      // app.pid is the launcher script's; the app itself is the Electron process that has this
      // run's profile and is no helper.
      pid = Number(
        execFileSync('/bin/sh', ['-c', `pgrep -f -- '--user-data-dir=${app.userData}' | while read p; do ps -o command= -p $p | grep -q -- '--type=' || { ps -o command= -p $p | grep -q 'Electron.app/Contents/MacOS/Electron' && echo $p; }; done | head -1`]).toString().trim(),
      )
      if (!pid) throw new Error('no Electron process for this run')
      const t0 = Date.now()
      if (how === 'cmd-q') {
        osa(`tell application "System Events" to set frontmost of (${proc(pid)}) to true`)
        osa(`tell application "System Events" to keystroke "q" using command down`)
        if (state !== 'idle') {
          // The note: omni carries on, or is waiting. Its one button is Quit.
          await sleep(1500)
          await until('the note', () => {
            try {
              return osa(`tell application "System Events" to tell (${proc(pid)}) to return name of every button of sheet 1 of window 1`).includes('Quit')
            } catch {
              return false
            }
          }, 10_000)
          const said = osa(`tell application "System Events" to tell (${proc(pid)}) to return value of every static text of sheet 1 of window 1`)
          check(`${how} ${state}: the note says ${state === 'working' ? 'omni keeps going' : 'omni is waiting'}`, state === 'working' ? said.includes('keep working') : said.includes('waiting for you'), said)
          osa(`tell application "System Events" to tell (${proc(pid)}) to click button "Quit" of sheet 1 of window 1`)
          console.log(`    answered after ${Date.now() - t0} ms`)
        }
      } else {
        process.kill(pid, 'SIGTERM')
      }
      await until('the app to end', () => !alive(pid), 80_000).then(
        () => check(`${how} ${state}: the app ended by itself`, true),
        () => {
          try {
            execFileSync('/usr/bin/sample', [String(pid), '2', '-file', process.env.SAMPLE ?? '/tmp/omni-quit.sample.txt'])
          } catch {}
          console.log(execFileSync('/bin/ps', ['-o', 'pid,ppid,stat,command', '-p', String(pid)]).toString().slice(0, 300))
          check(`${how} ${state}: the app ended by itself`, false, 'it was still running after 80 s')
          process.kill(pid, 'SIGKILL')
        },
      )
      console.log(`    ${Date.now() - t0} ms`)
      c.close()
    } catch (e) {
      check(`${how} ${state}`, false, String(e))
      if (app && alive(app.pid)) process.kill(app.pid, 'SIGKILL')
      if (typeof pid === 'number' && pid && alive(pid)) process.kill(pid, 'SIGKILL')
    } finally {
      daemon.kill()
      await model.close?.()
      await sleep(1500)
      removeScratch(root)
    }
  }
}
process.exit(failed ? 1 : 0)
