// Putting back a tidy-up, and the agent deleting to the Trash, in the built app in real
// Electron. The daemon's omni home is a scratch one, but its HOME is the account's own:
// only then does it use macOS's Trash, which is what has to work without Full Disk
// Access. So made-up files, under a name nothing else has, go to the account's real
// Trash, and are taken out of it again at the end, by name. Nothing else in the Trash is
// read or touched. macOS only, and only when asked. `npm run build` first.
//   node scripts/live-trash.mjs <omni-binary> --real-trash [--shots=dir]
import { randomBytes } from 'node:crypto'
import { existsSync, mkdirSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { homedir } from 'node:os'
import { join } from 'node:path'
import { fakeModel } from './lib/fake-model.mjs'
import { openApp, putOnPath } from './lib/live.mjs'
import { answers, connect, removeScratch, scratchHome, scratchRoot, serve, sleep, until } from './lib/scratch.mjs'

const args = process.argv.slice(2)
const exe = args.find((a) => !a.startsWith('--'))
const shots = args.find((a) => a.startsWith('--shots='))?.split('=')[1]
if (process.platform !== 'darwin' || !args.includes('--real-trash') || !exe) {
  console.error('usage: node scripts/live-trash.mjs <omni-binary> --real-trash [--shots=dir] (macOS: it uses the account’s Trash)')
  process.exit(2)
}
if (shots) mkdirSync(shots, { recursive: true })

const results = []
const check = (name, ok, detail = '') => {
  results.push({ name, ok })
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${name}${ok || !detail ? '' : `: ${detail}`}`)
}

const token = randomBytes(6).toString('hex')
const trash = join(homedir(), '.Trash')
const old = `old-${token}.txt`
const drafts = `drafts-${token}`
const draft = `draft-${token}.txt`
const inTrash = [join(trash, old), join(trash, draft)]

// Without Full Disk Access the Trash can't be listed, which is the case this is for.
let listable = true
try {
  readdirSync(trash)
} catch (error) {
  listable = error.code !== 'EPERM'
}
check('runs without Full Disk Access (the Trash can’t be listed)', !listable)

const root = scratchRoot('omni-trash-')
const model = await fakeModel({ reply: 'Done.' })
const home = scratchHome(root, model.url)
const project = join(root, 'work')
const fakes = join(root, 'bin')
mkdirSync(project)
mkdirSync(fakes)
const files = {
  'invoice.pdf': 'an invoice\n',
  'photo.jpg': 'a picture\n',
  'notes.txt': 'notes\n',
  [old]: 'old notes\n',
  [`${drafts}/${draft}`]: 'a draft\n',
}
for (const [name, body] of Object.entries(files)) {
  mkdirSync(join(project, name, '..'), { recursive: true })
  writeFileSync(join(project, name), body)
}
const tree = () => {
  const out = {}
  const walk = (dir, rel) => {
    for (const e of readdirSync(dir, { withFileTypes: true })) {
      const r = rel ? `${rel}/${e.name}` : e.name
      if (e.isDirectory()) walk(join(dir, e.name), r)
      else out[r] = readFileSync(join(dir, e.name), 'utf8')
    }
  }
  walk(project, '')
  return out
}
const same = (a, b) => JSON.stringify(Object.entries(a).sort()) === JSON.stringify(Object.entries(b).sort())

putOnPath(fakes, exe)
const daemon = serve(exe, home)
let app
let c
try {
  await until('the daemon', () => answers(home))
  app = await openApp({ root, home, out: shots ?? root })
  const { evalJs, waitFor, press } = app
  const shot = (name) => (shots ? app.shot(name) : Promise.resolve())
  c = await connect(home)
  await waitFor('No sessions yet', 20_000)
  const { session } = await c.call('session.create', { clientMsgId: 'trash', path: project, name: 'tidy-up' })
  await until('the row', () => evalJs(`[...document.querySelectorAll('.row')].some((r) => r.innerText.includes('tidy-up'))`))
  await evalJs(`[...document.querySelectorAll('.row')].find((r) => r.innerText.includes('tidy-up')).click()`)
  const slot = '.slot:not([hidden])'
  const say = async (words) => {
    await app.type(`${slot} .box textarea`, words)
    await press('Enter')
  }
  const idle = () => until('the turn to end', async () => (await c.call('session.get', { sessionId: session.id })).session.state === 'idle' && model.script.length === 0, 30_000)
  const panel = (sel) => evalJs(`document.querySelector(${JSON.stringify(`${slot} ${sel}`)})?.innerText ?? ''`)
  // Put back the latest turn from its card, as a person would, and read what it says.
  const putBackLatest = async () => {
    await until('the card', () => evalJs(`document.querySelectorAll('${slot} .putback').length > 0`), 15_000)
    await evalJs(`(() => { const cards = [...document.querySelectorAll('${slot} .putback')]; [...cards.at(-1).querySelectorAll('button')].find((b) => b.innerText.includes('Put back what this turn changed')).click() })()`)
    const plan = await until('the plan', () => panel('[role=alertdialog].putback-panel'), 15_000)
    await shot(`plan-${results.length}`)
    await evalJs(`[...document.querySelectorAll('${slot} .putback-panel .btn')].find((b) => b.innerText.trim() === 'Put back').click()`)
    const done = await until('the result', () => panel('[aria-label="Put back result"]'), 15_000)
    await shot(`result-${results.length}`)
    await evalJs(`[...document.querySelectorAll('${slot} .putback-panel .btn')].find((b) => b.innerText.trim() === 'Done')?.click()`)
    return { plan, done }
  }
  const before = tree()

  // A tidy-up: files moved into new folders. Putting it back moves them back, through no
  // Trash, and leaves one copy of each.
  model.script.push({ run: 'mkdir -p Finance/2026 Photos && mv invoice.pdf Finance/2026/ && mv photo.jpg Photos/' }, { say: 'Tidied.' })
  await say('Tidy up my folder')
  await idle()
  check('the turn moved the files', existsSync(join(project, 'Finance/2026/invoice.pdf')) && !existsSync(join(project, 'invoice.pdf')))
  const tidy = await putBackLatest()
  check('the plan says the files move back', /Moved back to where/.test(tidy.plan), tidy.plan)
  check('the result says they were moved back', /moved 2 files back/i.test(tidy.done), tidy.done)
  check('the folder is as it was, one copy of each', same(tree(), before) && !existsSync(join(project, 'Finance')) && !existsSync(join(project, 'Photos')), JSON.stringify(Object.keys(tree())))

  // The agent deletes with trash: the person is asked, with the files named, and then they
  // are in the account's Trash.
  model.script.push({ run: `trash ${old} ${drafts}` }, { say: 'Moved them to the Trash.' })
  await say('Delete the old notes and the drafts')
  const card = `${slot} [aria-label="Approval request"]`
  const asked = await until('the question', () => evalJs(`document.querySelector(${JSON.stringify(card)})?.innerText ?? ''`), 15_000)
  await shot('delete-ask')
  check('the person is asked first, with the files named', asked.includes(old) && asked.includes(draft), asked)
  check('nothing has gone before the answer', existsSync(join(project, old)))
  await evalJs(`[...document.querySelectorAll(${JSON.stringify(`${card} .btn`)})].find((b) => b.innerText.trim().startsWith('Allow')).click()`)
  await idle()
  check('the files left the folder', !existsSync(join(project, old)) && !existsSync(join(project, drafts)))
  check('they are in the Trash, whole, without Full Disk Access', inTrash.every(existsSync) && readFileSync(inTrash[0], 'utf8') === 'old notes\n')

  // Putting back that turn brings them back.
  const back = await putBackLatest()
  check('putting the turn back brings them back', readFileSync(join(project, old), 'utf8') === 'old notes\n' && existsSync(join(project, drafts, draft)), back.done)
  check('the app had nothing to complain of', app.problems.length === 0, app.problems.join(' | '))
} catch (error) {
  check('the run finished', false, error.stack)
} finally {
  app?.close?.()
  c?.close()
  daemon.kill()
  await model.close()
  // Only what this run put in the Trash, by its own name.
  for (const p of inTrash) rmSync(p, { force: true })
  check('the Trash holds nothing of this run', !inTrash.some(existsSync))
  removeScratch(root)
}
const failed = results.filter((r) => !r.ok)
console.log(failed.length ? `${failed.length} of ${results.length} checks failed` : `all ${results.length} checks passed`)
process.exit(failed.length ? 1 : 0)
