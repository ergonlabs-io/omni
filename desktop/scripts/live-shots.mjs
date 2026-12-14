// The built app in real Electron, against a daemon on a scratch home and a model on
// loopback. No real key can be found and ~/.omni is never touched. Run `npm run build`
// first, and give it the daemon binary.
//   node scripts/live-shots.mjs <omni-binary> <out-dir> [--no-model]
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { fakeModel, modelConf } from './lib/fake-model.mjs'
import { openApp, putOnPath, terminal } from './lib/live.mjs'
import { removeScratch, scratchHome, scratchRoot, serve, sleep, until, answers } from './lib/scratch.mjs'

const [exe, out, flag] = process.argv.slice(2)
const noModel = flag === '--no-model'
mkdirSync(out, { recursive: true })

const root = scratchRoot('omni-live-')
const model = await fakeModel({ reply: 'Done. The **fake model** answered, and nothing left this machine.\n\n- `api/orders.go` holds the change\n- run `go test ./...` next' })
const home = scratchHome(root, model.url)
if (noModel) writeFileSync(join(home, 'omni.conf'), '')
const project = join(root, 'work')
mkdirSync(project)
writeFileSync(join(project, 'a.txt'), 'hello\n')

// Fake agents first on PATH, so no screenshot can show a real account.
const agents = join(root, 'agents')
mkdirSync(agents)
// With no command it's a session in a terminal, which runs until told to stop. omni may
// hand it a --settings first.
const fakeAgent = (name, status) =>
  writeFileSync(
    join(agents, name),
    `#!/bin/sh\ncase "$1" in --version) /bin/echo 1.2.3 ;; ''|--settings=*) while [ ! -e ${JSON.stringify(join(agents, 'stop'))} ]; do /bin/sleep 0.1; done ;; *) ${status} ;; esac\n`,
    { mode: 0o755 },
  )
fakeAgent('claude', `if [ -f ${JSON.stringify(join(agents, 'signed-in'))} ]; then /bin/echo '{"loggedIn":true,"authMethod":"claude.ai","subscriptionType":"max"}'; else /bin/echo '{"loggedIn":false}'; exit 1; fi`)
fakeAgent('codex', `/bin/echo 'Not logged in'; exit 1`)
putOnPath(agents, exe)

const daemon = serve(exe, home)
let app
try {
  await until('the daemon', () => answers(home))
  app = await openApp({ root, home, out })
  const { userData, send, evalJs, text, resize, waitFor, shot, click, type } = app
  const enter = () => app.press('Enter')

  await waitFor('No sessions yet', 20_000)
  if (noModel) await waitFor('Connect a model', 10_000)
  await shot('01-live-empty')

  const { OmniClient } = await import('@ergonlabs/omni-client')
  const { connectSocket, socketPath } = await import('@ergonlabs/omni-client/node')
  const c = await OmniClient.connect(await connectSocket(socketPath(home)), { client: { name: 'omni-desktop-script', version: '0.0.1' } })
  const { session } = await c.call('session.create', { clientMsgId: 'a', path: project, name: 'order-validation', input: { content: [{ type: 'text', text: 'Say hello and tell me what changed.' }] } })
  await until('the row', () => evalJs(`document.querySelectorAll('.row').length > 0`))
  await evalJs(`document.querySelector('.row').click()`)
  await until('the turn', async () => /fake model|no model/.test(await text()), 20_000)
  await shot('02-live-turn')
  if (noModel) {
    // Setting a model mends the session with nothing restarted, which is what the app says.
    writeFileSync(join(home, 'omni.conf'), modelConf(model.url))
    await until('the note to go by itself', () => evalJs(`!document.querySelector('.setup')`), 10_000)
    await type('.box textarea', 'Say hello again.')
    await enter()
    await waitFor('fake model', 20_000)
    await shot('03-live-mended')
    throw 'done'
  }

  model.script.push({ run: { command: 'curl https://example.test/health', escalate: 'network', justification: 'The health check needs the network.' } }, { run: 'printf "one\\ntwo\\nthree\\n"' }, { say: 'Both commands ran, and the output is in the tool rows.' })
  await type('.box textarea', 'Now run a command.')
  await enter()
  await waitFor('Allow', 20_000)
  await shot('03-live-approval')
  await evalJs(`[...document.querySelectorAll('button')].find((b) => b.innerText.trim().startsWith('Allow'))?.click()`)
  await waitFor('Both commands', 20_000)
  await shot('04-live-after')

  // Attaching, all three ways, and a real turn that reads the daemon's copy. The first
  // file comes from the picker, as it would from a person's disk.
  const canary = 'ATTACHED-FILE-CANARY'
  const notes = join(root, 'elsewhere', 'release notes.txt')
  mkdirSync(join(root, 'elsewhere'))
  writeFileSync(notes, `${canary}\n`)
  const { root: doc } = await send('DOM.getDocument')
  const { nodeId } = await send('DOM.querySelector', { nodeId: doc.nodeId, selector: '.box input[type=file]' })
  await send('DOM.setFileInputFiles', { nodeId, files: [notes] })
  const chips = (n) => until(`${n} chips`, () => evalJs(`document.querySelectorAll('.chips .chip').length === ${n} && !document.querySelector('.chips .spin')`), 10_000)
  await chips(1)

  // A pasted image reaches the daemon, which says no before anything is sent.
  const transfer = (name, type, body) => `(() => { const d = new DataTransfer(); d.items.add(new File([${JSON.stringify(body)}], ${JSON.stringify(name)}, { type: ${JSON.stringify(type)} })); return d })()`
  await evalJs(`document.querySelector('.box textarea').dispatchEvent(new ClipboardEvent('paste', { clipboardData: ${transfer('screenshot.png', 'image/png', 'x')}, bubbles: true, cancelable: true }))`)
  await waitFor('be shown images', 10_000)
  if (!(await evalJs(`document.querySelector('[aria-label="Send"]').disabled`))) throw new Error('Send stayed on with a refused file')
  await shot('04a-live-attach-refused')
  await evalJs(`document.querySelector('[aria-label="Remove screenshot.png"]').click()`)
  await chips(1)

  // Dropped anywhere in the session.
  await evalJs(`document.querySelector('.session').dispatchEvent(new DragEvent('drop', { dataTransfer: ${transfer('dropped.log', 'text/plain', 'a log line\n')}, bubbles: true, cancelable: true }))`)
  await chips(2)
  await shot('04b-live-attach-chips')

  model.script.push(
    { run: (body) => `cat "${/read-only copy is at (\S+) \(/.exec(body)?.[1]}"` },
    { say: 'I read the attached file.' },
  )
  await type('.box textarea', 'What does this say?')
  await enter()
  await waitFor('I read the attached file', 20_000)
  if (await evalJs(`document.querySelectorAll('.chips .chip').length !== 0`)) throw new Error('the chips stayed after sending')
  const said = await text()
  if (said.includes('read-only copy')) throw new Error("the daemon's note to the model showed in the transcript")
  if (!said.includes('release notes.txt')) throw new Error('the transcript left out the file')
  const sentTo = model.requests.at(-1)
  if (!sentTo.includes(canary)) throw new Error('the model never saw what is in the file')
  if (sentTo.includes(join(root, 'elsewhere'))) throw new Error('the folder the file came from reached the model')
  const sessionNow = (await c.call('session.get', { sessionId: session.id })).session
  if (!sessionNow.tainted) throw new Error('attaching a file left the session untainted')
  await shot('04c-live-attach-sent')

  // Stop, in the composer, and Up to recall what you said.
  model.script.push({ hang: true })
  await type('.box textarea', 'Take your time.')
  await enter()
  await until('the status line', () => evalJs(`!!document.querySelector('.strip')`))
  await sleep(1500)
  const followed = await evalJs(`(() => { const l = document.querySelector('.log'); return l.scrollHeight - l.scrollTop - l.clientHeight < 40 })()`)
  if (!followed) throw new Error('sending a message after an approval did not bring the view to the end')
  await shot('05-live-running')
  await evalJs(`document.querySelector('[aria-label="Stop"]').click()`)
  await until('the turn to stop', () => evalJs(`!document.querySelector('.strip')`), 15_000)
  await evalJs(`document.querySelector('.box textarea').focus()`)
  const up = { key: 'ArrowUp', code: 'ArrowUp', windowsVirtualKeyCode: 38 }
  await send('Input.dispatchKeyEvent', { type: 'keyDown', ...up })
  await send('Input.dispatchKeyEvent', { type: 'keyUp', ...up })
  await sleep(100)
  const recalled = await evalJs(`document.querySelector('.box textarea').value`)
  if (recalled !== 'Take your time.') throw new Error(`Up recalled ${JSON.stringify(recalled)}`)
  await evalJs(`(() => { const t = document.querySelector('.box textarea'); Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set.call(t, ''); t.dispatchEvent(new Event('input', { bubbles: true })) })()`)

  // Reading back pauses the view, and the pill brings it home.
  await resize(1280, 480)
  await sleep(300)
  await evalJs(`document.querySelector('.log').scrollTop = 0`)
  await sleep(200)
  await shot('06-live-pill')
  await click('Jump to latest')
  await sleep(200)
  const atEnd = await evalJs(`(() => { const l = document.querySelector('.log'); return l.scrollHeight - l.scrollTop - l.clientHeight < 40 })()`)
  if (!atEnd) throw new Error('Jump to latest did not reach the end')

  // A narrow window: the rail floats when asked for.
  await resize(900, 700)
  await sleep(300)
  if (await evalJs(`!!document.querySelector('.rail')`)) throw new Error('the rail should start hidden in a narrow window')
  await evalJs(`document.querySelector('[aria-label="Show or hide details"]').click()`)
  await sleep(250)
  await shot('07-live-narrow-rail')
  await resize(1280, 820)
  await sleep(200)

  const key = (k) => evalJs(`document.dispatchEvent(new KeyboardEvent('keydown', { key: ${JSON.stringify(k)}, metaKey: true, bubbles: true }))`)
  await key('b')
  await sleep(200)
  await shot('08-live-no-sidebar')
  await key('b')
  await key('k')
  await sleep(200)
  await shot('09-live-palette')
  await evalJs(`document.querySelector('.palette input').dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))`)
  await sleep(100)
  await key('n')
  await sleep(200)
  await shot('10-live-new')
  await evalJs(`document.querySelector('.sheet .btn.ghost')?.click()`)
  await sleep(100)

  // Settings, against the real daemon: sign in in a terminal, come back, and link.
  await key(',')
  await waitFor('Settings')
  await click('Models & accounts')
  await waitFor('claude auth login')
  await shot('11-live-settings-signed-out')
  writeFileSync(join(agents, 'signed-in'), '')
  await sleep(2200) // one answer stands for two seconds
  await click('Check again')
  await waitFor('Use Claude Code in omni')
  await click('Use Claude Code in omni')
  await waitFor('Stop using in omni')
  const linked = (await c.call('agent.status', {})).agents.find((a) => a.name === 'claude')
  if (!linked.linked) throw new Error('the click did not reach the daemon')
  await shot('12-live-settings-linked')
  await click('Sandbox & privacy')
  await waitFor('What omni keeps')
  await shot('13-live-settings-sandbox')
  await click('MCP servers')
  await waitFor('No servers yet')
  await shot('14-live-settings-mcp')
  await click('Notifications')
  await waitFor('Bounce the dock')
  await evalJs(`document.querySelector('[aria-label="Bounce the dock"]').click()`)
  await sleep(200)
  await shot('15-live-settings-notifications')
  const saved = JSON.parse(readFileSync(join(userData, 'prefs.json'), 'utf8'))
  if (!saved.bounce) throw new Error('the setting did not reach the main process')
  await evalJs(`document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))`)

  // A linked agent: the app shows the daemon's command, a shell runs it as a person
  // would, and the app opens what that started. Nothing else starts the agent.
  await key('n')
  await waitFor('Claude Code')
  await shot('16-live-new-agents')
  await click('Claude Code')
  await waitFor('Run this in your own terminal')
  await shot('17-live-new-agent-command')
  const line = await evalJs(`document.querySelector('.agent-run code').innerText`)
  if (!line.endsWith(' claude') || !line.startsWith('cd ')) throw new Error(`the command was ${line}`)
  const before = (await c.call('session.list', {})).sessions.length
  if ((await c.call('session.list', {})).sessions.some((s) => s.kind === 'wrapped:claude')) throw new Error('a claude session was there before anyone ran one')
  const shell = terminal(line, home)
  await until('the sheet to close', async () => !(await evalJs(`!!document.querySelector('.sheet')`)), 15_000)
  const after = (await c.call('session.list', {})).sessions
  const started = after.find((s) => s.kind === 'wrapped:claude')
  if (after.length !== before + 1 || !started) throw new Error('running the command did not make one claude session')
  await until('the session to open', async () => evalJs(`!!document.querySelector('.session')`))
  await shot('18-live-agent-session')
  // Nothing carries a message to it, so the composer says what the daemon says, and
  // the daemon refuses one that's sent anyway and logs nothing.
  const { session: wrapped } = await c.call('session.get', { sessionId: started.id })
  if (!wrapped.inputRefused?.includes('runs in a terminal')) throw new Error(`the session says ${wrapped.inputRefused}`)
  await until('the composer to say why', async () => (await evalJs(`document.querySelector('.slot:not([hidden]) .box.resume')?.innerText`)) === wrapped.inputRefused)
  if (await evalJs(`!!document.querySelector('.slot:not([hidden]) textarea')`)) throw new Error('a terminal session still has a message box')
  const err = await c.call('session.submit', { sessionId: started.id, clientMsgId: 'live-terminal', input: 'hello' }).then(() => undefined, (e) => e)
  if (err?.message !== wrapped.inputRefused) throw new Error(`session.submit answered ${err?.message}`)
  const stop = await c.call('session.interrupt', { sessionId: started.id }).then(() => undefined, (e) => e)
  if (stop?.data?.code !== 'not_native') throw new Error(`session.interrupt answered ${stop?.message}`)
  if ((await c.call('session.get', { sessionId: started.id })).session.lastSeq !== wrapped.lastSeq) throw new Error('a refused message or stop reached the log')
  writeFileSync(join(agents, 'stop'), '')
  await new Promise((done) => shell.once('exit', done))
  console.log(JSON.stringify(await c.call('session.list', {})).slice(0, 300))
  c.close()
} catch (e) {
  if (e !== 'done') {
    console.error(e)
    process.exitCode = 1
  }
} finally {
  app?.close()
  daemon.kill()
  await sleep(500)
  await model.close()
  removeScratch(root)
  if (app?.problems.length) {
    console.error('CONSOLE:\n' + [...new Set(app.problems)].join('\n'))
    process.exitCode = 1
  }
}
