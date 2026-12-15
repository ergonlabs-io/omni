// The typed client's round-trip contract (@ergonlabs/omni-client/contract), run against the
// omni daemon built from this same repository, started on a scratch home with a fake model
// on loopback. A change on either side of the protocol fails here, before it reaches a person.
//   npm run contract
// OMNI_BIN uses a daemon that is already built instead.
// Needs no keys and no network, and never touches ~/.omni: the home is a throwaway.
import { execFileSync } from 'node:child_process'
import { copyFileSync, existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { runContract } from '@ergonlabs/omni-client/contract'
import { connectSocket, socketPath } from '@ergonlabs/omni-client/node'
import { OmniClient } from '@ergonlabs/omni-client'
import { fakeModel, modelConf } from './lib/fake-model.mjs'
import { connect, removeScratch, scratchRoot, serve, until } from './lib/scratch.mjs'

const repo = resolve(dirname(fileURLToPath(import.meta.url)), '..')
// The repository root: the daemon is built from the same commit as the app.
const omni = resolve(repo, '..')
const step = (text) => console.log(`\n== ${text}`)
const assert = (ok, what) => {
  if (!ok) throw new Error(what)
  console.log(`ok   ${what}`)
}

// What the project settings screen depends on, against the real daemon: a value with its layer,
// a refusal that names the key, a loosening that is refused until confirmed and then logged,
// a stale revision, and a reset. Fake folder, fake project, nothing outside the scratch home.
async function projectSettings(socket, folder) {
  mkdirSync(folder, { recursive: true })
  const client = await OmniClient.connect(socket, { client: { name: 'contract-settings', version: '0' } })
  const fails = async (what, call, code) => {
    try {
      await call()
    } catch (e) {
      assert(e.code === code, `${what} (${e.code})`)
      return e
    }
    throw new Error(`${what}: the daemon accepted it`)
  }
  try {
    const { project } = await client.call('project.create', { clientMsgId: 'contract-settings-1', name: 'contract-settings', folders: [{ path: folder, access: 'rw' }] })
    const ref = { projectId: project.id }
    let got = await client.call('project.config.get', ref)
    assert(got.rev === 0 && got.keys.includes('bridge') && got.keys.includes('native.model'), 'a new project has no settings and the daemon lists the keys')
    assert(got.entries.every((e) => ['builtin', 'global', 'repo', 'project', 'env', 'command'].includes(e.layer)), 'every value says which layer set it')

    await fails('an unknown key is refused', () => client.call('project.config.set', { ...ref, key: 'native.modle', value: '"x"', ifRev: 0 }), 'invalid_params').then((e) => assert(e.message.includes('native.modle'), 'the refusal names the key'))
    assert((await client.call('project.config.get', ref)).rev === 0, 'a refusal changes nothing')

    const set = await client.call('project.config.set', { ...ref, key: 'native.model', value: '"claude-sonnet-5"', ifRev: 0 })
    assert(set.project.settingsRev === 1 && set.loosened.length === 0, 'a change that loosens nothing is made without asking')
    got = await client.call('project.config.get', ref)
    const model = got.entries.find((e) => e.key === 'native.model')
    assert(model?.layer === 'project' && model.source.includes(project.id), 'the value now says it is the project’s')

    // The bridge is on by default, so turning it off is the change: it takes the taint gate
    // away from wrapped agents, which loosens either way.
    const err = await fails('a loosening is refused without confirm', () => client.call('project.config.set', { ...ref, key: 'bridge', value: 'false', ifRev: 1 }), 'confirmation_required')
    assert(err.data.loosened?.[0]?.path === 'bridge', 'and says what it would loosen')
    assert((await client.call('project.config.get', ref)).rev === 1, 'nothing was written while it waited')
    const ok = await client.call('project.config.set', { ...ref, key: 'bridge', value: 'false', ifRev: 1, confirm: true })
    assert(ok.loosened[0]?.path === 'bridge' && ok.project.settingsRev === 2, 'confirm makes it')

    await fails('a stale revision is refused', () => client.call('project.config.set', { ...ref, key: 'nudge', value: 'true', ifRev: 1 }), 'settings_changed')

    const unset = await client.call('project.config.unset', { ...ref, key: 'native.model', ifRev: 2 })
    assert(unset.project.settingsRev === 3, 'a value is reset to inherited')
    assert((await client.call('project.config.get', ref)).entries.find((e) => e.key === 'native.model')?.layer !== 'project', 'and then comes from a lower layer')

    const history = (await client.call('project.config.history', ref)).changes
    assert(history.length === 3 && history[1].loosened?.[0]?.path === 'bridge' && history[1].confirmed === true, 'the log has every change, and says the loosening was confirmed')
  } finally {
    client.close()
  }
}

// A PDF's password, against the real daemon. The fixture is a one-page PDF made by
// omni's pdftest.Encrypted, with the user password below (not a secret: it is only in this repo).
// A session reads it, which makes the daemon ask the person; the asks, a wrong password and the
// right one are the calls the app makes (passwordApi.ts, and unlock in main/documentPassword.ts).
// Afterwards the password must be nowhere under the scratch home.
const PDF_PASSWORD = 's3cret'
async function pdfPassword(socket, home, folder) {
  mkdirSync(folder, { recursive: true })
  copyFileSync(join(repo, 'scripts/fixtures/locked.pdf'), join(folder, 'locked.pdf'))
  const client = await OmniClient.connect(socket, { client: { name: 'contract-password', version: '0' } })
  const asks = async (c, sessionId) => (await c.call('document.passwordAsks', { sessionId })).asks
  const fails = async (what, call, code) => {
    try {
      await call()
    } catch (e) {
      assert(e.code === code, `${what} (${e.code})`)
      return e
    }
    throw new Error(`${what}: the daemon accepted it`)
  }
  try {
    const { session } = await client.call('session.create', { clientMsgId: 'contract-password-1', path: folder, name: 'contract-password' })
    const sessionId = session.id
    const idle = () => until('the turn to end', async () => (await client.call('session.get', { sessionId })).session.state === 'idle', 30_000)
    await idle()
    // Reading it is the command a session runs, with omni's own doc tool.
    model.script.push({ run: 'omni doc read locked.pdf' }, { say: 'It needs a password, and the person was asked.' })
    await client.call('session.submit', { sessionId, clientMsgId: 'contract-password-2', input: { content: [{ type: 'text', text: 'Read locked.pdf.' }] } })
    await until('the turn to end', async () => {
      const state = (await client.call('session.get', { sessionId })).session.state
      return state === 'idle' && model.script.length === 0
    }, 30_000)

    const notices = async (c) => {
      const out = []
      let from = 0
      for (;;) {
        const page = await c.call('session.read', { sessionId, from })
        for (const entry of page.entries ?? []) if (entry.item?.kind === 'notice' && entry.item.code === 'document_password') out.push(entry.item)
        if (!page.entries?.length || page.next <= from) return out
        from = page.next
      }
    }
    const [notice] = await notices(client)
    assert(notice?.documentAsk?.path.endsWith('locked.pdf'), 'a document_password notice names the file')
    assert(/^sha256:[0-9a-f]{64}$/.test(notice.documentAsk.hash), 'and the hash of the bytes that need it')
    const { hash } = notice.documentAsk

    let waiting = await asks(client, sessionId)
    assert(waiting.length === 1 && waiting[0].hash === hash && waiting[0].path.endsWith('locked.pdf'), 'document.passwordAsks lists the file')
    const again = await OmniClient.connect(await connectSocket(socketPath(home)), { client: { name: 'contract-password-again', version: '0' } })
    try {
      waiting = await asks(again, sessionId)
      assert(waiting.length === 1 && waiting[0].hash === hash, 'a client that connects later is told the same')
    } finally {
      again.close()
    }

    // The app sends it from its own connection, one call, and gets words back.
    const wrong = await fails('a wrong password is refused', () => client.call('document.password', { sessionId, hash, password: 'not-' + PDF_PASSWORD }), 'wrong_password')
    assert(typeof wrong.message === 'string' && wrong.message.length > 0 && !wrong.message.includes(PDF_PASSWORD), 'and comes with the daemon’s sentence, which never quotes a password')
    console.log(`     "${wrong.message}"`)
    waiting = await asks(client, sessionId)
    assert(waiting.length === 1 && waiting[0].hash === hash, 'the ask stays after a wrong password')

    await client.call('document.password', { sessionId, hash, password: PDF_PASSWORD })
    assert((await asks(client, sessionId)).length === 0, 'the right password opens it, and the ask is gone')
    try {
      await client.call('document.password', { sessionId, hash, password: PDF_PASSWORD })
      throw new Error('a file that is no longer waiting: the daemon took a password for it')
    } catch (e) {
      assert(e.code !== undefined, `a file that is no longer waiting is refused (${e.code})`)
    }
  } finally {
    client.close()
  }
  const found = []
  const look = (dir) => {
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
      const path = join(dir, entry.name)
      if (entry.isDirectory()) look(path)
      else if (entry.isFile() && readFileSync(path).includes(PDF_PASSWORD)) found.push(path)
    }
  }
  look(home)
  assert(found.length === 0, `the password is in no file under the scratch home${found.length ? ': ' + found.join(', ') : ''}`)
}

// The hidden-text mismatch marks, against the real daemon. The fixture is omni's
// pdftest.LyingMap: it draws "AMOUNT DUE 900 DOLLARS" with a text layer that says 100. A session
// copies it into place and runs `omni doc check`, which compares the page with how it is drawn
// (with the system's tesseract: no model is fetched). Then the pane's call, document.pages, must
// carry a 'mismatch' mark for the 100 that the app's own reading (document.ts) draws where the
// daemon put it, in plain words that say what the page shows.
async function pdfMismatch(socket, folder) {
  mkdirSync(folder, { recursive: true })
  copyFileSync(join(repo, 'scripts/fixtures/lying-text.pdf'), join(folder, 'source.pdf'))
  const { markKind, markTitle, boxStyle } = await import('../src/renderer/src/document.ts')
  const client = await OmniClient.connect(socket, { client: { name: 'contract-mismatch', version: '0' } })
  try {
    const { session } = await client.call('session.create', { clientMsgId: 'contract-mismatch-1', path: folder, name: 'contract-mismatch' })
    const sessionId = session.id
    const idle = () => until('the turn to end', async () => (await client.call('session.get', { sessionId })).session.state === 'idle', 30_000)
    await idle()
    model.script.push({ run: 'cp source.pdf lying.pdf && omni doc check lying.pdf' }, { say: 'Compared.' })
    await client.call('session.submit', { sessionId, clientMsgId: 'contract-mismatch-2', input: { content: [{ type: 'text', text: 'Copy source.pdf to lying.pdf and check it.' }] } })
    await until('the turn to end', async () => (await client.call('session.get', { sessionId })).session.state === 'idle' && model.script.length === 0, 60_000)

    let turnId
    for (let from = 0; ; ) {
      const page = await client.call('session.read', { sessionId, from })
      for (const entry of page.entries ?? []) if (entry.turnId && !turnId) turnId = entry.turnId
      if (!page.entries?.length || page.next <= from) break
      from = page.next
    }
    assert(turnId, 'the turn has an id')
    const got = await client.call('document.pages', { sessionId, turnId, path: 'lying.pdf', side: 'after' })
    const marks = (got.pages ?? []).flatMap((p) => p.marks ?? []).filter((m) => m.kind === 'mismatch')
    assert(marks.length === 1, `document.pages carries one mismatch mark (${marks.length})`)
    const [mark] = marks
    assert(mark.text === '100', 'it is on the text layer’s "100"')
    assert(mark.label.includes('"900"'), 'its label says what the page shows')
    assert(markKind(mark) === 'mismatch' && markTitle(mark) === 'Text and picture disagree', 'the app reads the kind and titles it plainly')
    assert(mark.boxes?.length === 1 && boxStyle(mark.boxes[0]) !== undefined, 'its box is one the app can draw on the page')
    console.log(`     "${mark.label}"`)
  } finally {
    client.close()
  }
}

// What the composer's model menu depends on: the session's models, and a switch that the
// session then reports and logs. Nothing runs a turn: the switch is for the next one.
async function modelMenu(socket, folder) {
  mkdirSync(folder, { recursive: true })
  const client = await OmniClient.connect(socket, { client: { name: 'contract-models', version: '0' } })
  try {
    const { session } = await client.call('session.create', { clientMsgId: 'contract-models-1', path: folder, name: 'contract-models' })
    const sessionId = session.id
    const menu = await client.call('session.models', { sessionId })
    assert(menu.switchable === true && menu.current === 'local-model', 'a native session can switch, and names its model')
    assert(menu.models.some((m) => m.model === 'local-model' && m.default), 'its model is in the menu, ticked')
    const got = await client.call('session.setModel', { sessionId, model: 'local-model-2', clientMsgId: 'contract-models-2' })
    assert(got.session.model === 'local-model-2', 'the session says the model it switched to')
    assert((await client.call('session.models', { sessionId })).current === 'local-model-2', 'and so does its menu')
    const { entries } = await client.call('session.read', { sessionId, from: 1 })
    const notice = entries.map((e) => e.item).find((i) => i?.kind === 'notice' && i.code === 'model_switched')
    assert(notice?.switch?.from === 'local-model' && notice?.switch?.to === 'local-model-2', 'the switch is on the log, from and to')
  } finally {
    client.close()
  }
}

// Putting back what a turn did, and the Trash, against the real daemon: what the put back
// card in the transcript depends on. A turn edits a file, makes one and deletes one with
// omni's own file tool, which asks first; the deleted one must be in the Trash of the fake
// home this daemon runs in, never the person's. Then one file of the turn is put back, a
// turn's other files and another turn's file stay, a change made since stops it, and the
// app's own words read what the daemon said.
async function putBack(socket, folder, userHome) {
  mkdirSync(folder, { recursive: true })
  writeFileSync(join(folder, 'a.txt'), 'before\n')
  writeFileSync(join(folder, 'gone.txt'), 'keep me\n')
  const { planParts, planState, resultLine } = await import('../src/renderer/src/putBackApi.ts')
  const client = await OmniClient.connect(socket, { client: { name: 'contract-putback', version: '0' } })
  const trash = process.platform === 'darwin' ? join(userHome, '.Trash') : join(userHome, '.local', 'share', 'Trash', 'files')
  try {
    const { session } = await client.call('session.create', { clientMsgId: 'contract-putback-1', path: folder, name: 'contract-putback' })
    const sessionId = session.id
    const idle = () => until('the turn to end', async () => (await client.call('session.get', { sessionId })).session.state === 'idle' && model.script.length === 0, 60_000)
    await until('the session', async () => (await client.call('session.get', { sessionId })).session.state === 'idle', 30_000)
    const patch = '*** Begin Patch\n*** Update File: a.txt\n-before\n+after\n*** Add File: new.txt\n+made by the turn\n*** Delete File: gone.txt\n*** End Patch'
    model.script.push({ tool: { name: 'read', input: { path: 'a.txt' } } }, { tool: { name: 'read', input: { path: 'gone.txt' } } }, { tool: { name: 'edit', input: { patch } } }, { say: 'Edited.' })
    await client.call('session.submit', { sessionId, clientMsgId: 'contract-putback-2', input: { content: [{ type: 'text', text: 'Edit the files.' }] } })
    // Deleting a file the person had asks first, and says which. The yes is the card's,
    // a click on an untainted session.
    const ask = await until('the ask before deleting', async () => (await client.call('approval.list', { sessionId })).approvals?.[0], 30_000)
    assert(JSON.stringify(ask.request).includes('gone.txt') && existsSync(join(folder, 'gone.txt')), 'deleting the person’s file asks first, naming it, and nothing has gone yet')
    await client.call('approval.decide', { sessionId, approvalId: ask.request.approvalId, decision: 'allow_once', clientMsgId: 'contract-putback-yes' })
    await idle()
    model.script.push({ run: 'echo extra > other.txt' }, { say: 'Added another.' })
    await client.call('session.submit', { sessionId, clientMsgId: 'contract-putback-3', input: { content: [{ type: 'text', text: 'And another.' }] } })
    await idle()

    assert(!existsSync(join(folder, 'gone.txt')), 'the file tool deleted gone.txt from the folder')
    assert(existsSync(join(trash, 'gone.txt')) && readFileSync(join(trash, 'gone.txt'), 'utf8') === 'keep me\n', 'and it is in the fake home’s Trash, whole')

    // The turn's own diff, which is what the card shows, by the turn's ID.
    const turns = []
    for (let from = 0; ; ) {
      const page = await client.call('session.read', { sessionId, from })
      for (const e of page.entries ?? []) if (e.item?.kind === 'diff' && !e.item.toolCallId && e.item.id.startsWith('diff:')) turns.push(e.item)
      if (!page.entries?.length || page.next <= from) break
      from = page.next
    }
    assert(turns.length === 2, `each turn that changed files has its own diff (${turns.length})`)
    const first = turns[0].id.slice('diff:'.length)
    assert(turns[0].changes.map((c) => c.path).sort().join() === 'a.txt,gone.txt,new.txt', 'the first turn’s diff names its three files')

    const plan = await client.call('session.revert', { sessionId, undoTurn: first, dryRun: true })
    assert(!plan.reverted && plan.restored?.includes('a.txt') && plan.restored?.includes('gone.txt') && plan.removed?.includes('new.txt'), 'a dry run says what putting back the turn would do')
    assert(plan.trashed?.includes('new.txt') && !plan.restored?.includes('other.txt'), 'the file it made would go to the Trash, and the other turn’s file is not touched')
    assert(planState(plan).blocked === false && planParts(plan).some((p) => p.text.includes('Trash')), 'the app reads the plan, and says the Trash')
    assert(readFileSync(join(folder, 'a.txt'), 'utf8') === 'after\n', 'a dry run changes nothing')

    const one = await client.call('session.revert', { sessionId, undoTurn: first, paths: ['a.txt'], clientMsgId: 'contract-putback-4' })
    assert(one.reverted && one.restored?.join() === 'a.txt', 'one file of the turn is put back')
    assert(readFileSync(join(folder, 'a.txt'), 'utf8') === 'before\n' && existsSync(join(folder, 'new.txt')) && readFileSync(join(folder, 'other.txt'), 'utf8') === 'extra\n', 'and only that file')
    console.log(`     "${resultLine(one)}"`)

    writeFileSync(join(folder, 'new.txt'), 'a person’s edit\n')
    const stopped = await client.call('session.revert', { sessionId, undoTurn: first, clientMsgId: 'contract-putback-5' })
    assert(!stopped.reverted && stopped.conflicts?.some((c) => c.path === 'new.txt'), 'a change made since stops putting back the turn, and is named')
    assert(!existsSync(join(folder, 'gone.txt')) && readFileSync(join(folder, 'new.txt'), 'utf8') === 'a person’s edit\n', 'and nothing at all changed')
    assert(planState(stopped).forcible, 'the app offers to go ahead, keeping a copy')

    const back = await client.call('session.revert', { sessionId, undoTurn: first, paths: ['gone.txt'], clientMsgId: 'contract-putback-6' })
    assert(back.reverted && readFileSync(join(folder, 'gone.txt'), 'utf8') === 'keep me\n', 'the deleted file is put back by itself')

    const forced = await client.call('session.revert', { sessionId, undoTurn: first, paths: ['new.txt'], force: true, clientMsgId: 'contract-putback-7' })
    assert(forced.reverted && forced.trashed?.includes('new.txt') && !existsSync(join(folder, 'new.txt')), 'going ahead takes the made file away, to the Trash')
    assert(readFileSync(join(trash, 'new.txt'), 'utf8') === 'a person’s edit\n', 'with the person’s edit in it')
    const undone = await client.call('session.revert', { sessionId, checkpoint: forced.undo, clientMsgId: 'contract-putback-8' })
    assert(undone.reverted && readFileSync(join(folder, 'new.txt'), 'utf8') === 'a person’s edit\n', 'and undoing that brings it back')

    const { entries } = await client.call('session.read', { sessionId, from: 1 })
    assert(entries.some((e) => e.item?.kind === 'notice' && e.item.code === 'checkpoint_reverted' && e.item.text.includes('put back')), 'the session is told what was put back')
  } finally {
    client.close()
  }
}

const root = scratchRoot('omni-contract-')
const model = await fakeModel()
let daemon
let code = 0
try {
  let bin = process.env.OMNI_BIN
  if (!bin) {
    if (!existsSync(join(omni, 'cmd/omni'))) throw new Error(`no omni daemon source at ${omni}. Set OMNI_BIN to a built daemon.`)
    step(`build the daemon from ${omni}`)
    bin = join(root, 'omni')
    execFileSync('go', ['build', '-o', bin, './cmd/omni'], { cwd: omni, stdio: 'inherit', env: { ...process.env, CGO_ENABLED: '0' } })
  }
  console.log(execFileSync(bin, ['--version']).toString().trim())

  // Not ~/.omni, and not a home with a model yet: the daemon has to say so, then notice one.
  const home = join(root, 'home')
  mkdirSync(home, { recursive: true, mode: 0o700 })
  const project = join(root, 'project')
  mkdirSync(project)
  // The daemon's own HOME, so its Trash, and anything else it keeps for the person, is
  // a throwaway too.
  const userHome = join(root, 'user')
  mkdirSync(userHome, { mode: 0o700 })
  daemon = serve(bin, home, userHome)
  const up = () => until('the daemon', async () => connectSocket(socketPath(home)).catch(() => undefined), 20_000)

  step('a model is missing, and then one set with nothing restarted')
  const client = await OmniClient.connect(await up(), { client: { name: 'contract', version: '0' } })
  const before = await client.call('daemon.status', {})
  assert(before.model.ready === false && before.model.reasonCode === 'no_model', 'a fresh home says no_model')
  writeFileSync(join(home, 'omni.conf'), modelConf(model.url), { mode: 0o600 })
  const after = await client.call('daemon.status', {})
  assert(after.model.ready === true, 'the fake model is seen without a restart')
  client.close()

  step('round trip (the client package’s runContract)')
  await runContract(await up(), project)
  console.log('ok   round trip')
  step('project settings: what the settings screen draws')
  await projectSettings(await up(), join(root, 'settings-folder'))
  console.log('ok   project settings')
  step('the composer’s model menu')
  await modelMenu(await up(), join(root, 'models-folder'))
  console.log('ok   model menu')
  step('putting back what a turn changed, and the Trash: what the put back card draws')
  await putBack(await up(), join(root, 'putback-folder'), userHome)
  console.log('ok   put back')
  step('a PDF’s password: what the password field draws')
  await pdfPassword(await up(), home, join(root, 'password-folder'))
  console.log('ok   pdf password')
  step('a PDF’s hidden-text mismatch marks: what the document pane draws')
  // The daemon compares pages with the system's tesseract and fetches nothing, so without one
  // there is nothing to compare: say so rather than pass or fail on a machine that has no OCR.
  let hasOCR = true
  try {
    execFileSync('tesseract', ['--version'], { stdio: 'ignore' })
  } catch {
    hasOCR = false
  }
  if (hasOCR) {
    await pdfMismatch(await up(), join(root, 'mismatch-folder'))
    console.log('ok   pdf mismatch')
  } else console.warn('skipped: no tesseract on this machine, so the daemon cannot compare a page with how it is drawn')
  console.log(`\nthe fake model took ${model.requests.length} request(s), and nothing else was reachable`)
} catch (error) {
  code = 1
  console.error(`\ncontract: ${error.stack ?? error.message}`)
} finally {
  daemon?.kill('SIGKILL')
  await model.close()
  removeScratch(root)
}
process.exit(code)
