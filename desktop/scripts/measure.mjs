// Installer size and idle memory, from the built dmg against a fake model on loopback.
// npm run package, then npm run measure. Each run adds a line to
// docs/measurements.jsonl, and the numbers are held to packaging/budget.json: it exits
// nonzero if any is over. The release workflow runs it, so a build that has grown past
// the budget doesn't ship.
import { execFileSync } from 'node:child_process'
import { appendFileSync, mkdirSync, readFileSync, statSync, writeFileSync } from 'node:fs'
import { arch, totalmem } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { overBudget, report } from './lib/budget.mjs'
import { App, builtDmg, install, rssKB } from './lib/app.mjs'
import { fakeModel } from './lib/fake-model.mjs'
import { answers, connect, pidsOf, removeScratch, scratchHome, scratchRoot, sleep, until } from './lib/scratch.mjs'

const SESSIONS = 5 // what §10 of docs/design.md budgets for
const SETTLE_MS = 15_000
const SAMPLES = 5

const repo = resolve(dirname(fileURLToPath(import.meta.url)), '..')
const mb = (kb) => Math.round(kb / 102.4) / 10

const model = await fakeModel()
const root = scratchRoot()
let code = 0
try {
  const home = scratchHome(root, model.url)
  const folder = join(root, 'work')
  mkdirSync(folder)
  writeFileSync(join(folder, 'README'), 'scratch\n')

  const dmg = builtDmg()
  const appPath = install(dmg, root)
  const sidecar = join(appPath, 'Contents/Resources/bin/omni')
  const size = (path) => Number(execFileSync('du', ['-sk', path]).toString().split('\t')[0]) * 1024

  const app = new App(appPath, home, join(root, 'data'))
  const window = await app.open()
  await until('the daemon', () => answers(home))
  await window.waitFor('New session')

  // The middle of several samples: RSS. Shared pages count once per process, so the
  // app's total reads high. It's for comparing runs, not for adding to a Mac's memory.
  const sample = async () => {
    await sleep(SETTLE_MS)
    const runs = []
    for (let i = 0; i < SAMPLES; i++) {
      const appKB = app.allPids().reduce((sum, pid) => sum + rssKB(pid), 0)
      const daemonKB = pidsOf(`${root}.*omni serve`).reduce((sum, pid) => sum + rssKB(pid), 0)
      runs.push({ appKB, daemonKB })
      await sleep(1000)
    }
    const middle = (key) => runs.map((r) => r[key]).sort((a, b) => a - b)[Math.floor(SAMPLES / 2)]
    return { appMB: mb(middle('appKB')), daemonMB: mb(middle('daemonKB')), processes: app.allPids().length + 1 }
  }
  const noSessions = await sample()

  const client = await connect(home)
  for (let i = 0; i < SESSIONS; i++) {
    await client.call('session.create', { clientMsgId: `measure-${i}`, path: folder, input: { content: [{ type: 'text', text: `session ${i}` }] } })
  }
  await until('every reply', () => model.requests.length >= SESSIONS)
  client.close()
  await until('the sessions in the list', async () => (await window.eval(`document.querySelectorAll('.row').length`)) >= SESSIONS)
  for (let i = 0; i < SESSIONS; i++) {
    await window.eval(`document.querySelectorAll('.row')[${i}].click()`)
    await sleep(300)
  }
  const warmSessions = await sample()
  await app.quit()

  const line = {
    at: new Date().toISOString(),
    commit: execFileSync('git', ['rev-parse', '--short', 'HEAD'], { cwd: repo }).toString().trim(),
    daemon: execFileSync(sidecar, ['--version']).toString().trim(),
    arch: arch(),
    memGB: Math.round(totalmem() / 2 ** 30),
    dmgMB: Math.round(statSync(dmg).size / 1e5) / 10,
    appMB: Math.round(size(appPath) / 1e5) / 10,
    sidecarMB: Math.round(size(sidecar) / 1e5) / 10,
    idle: { noSessions, warmSessions },
  }
  console.log(JSON.stringify(line, null, 2))
  appendFileSync(join(repo, 'docs/measurements.jsonl'), `${JSON.stringify(line)}\n`)

  const rows = overBudget(line, JSON.parse(readFileSync(join(repo, 'packaging/budget.json'), 'utf8')))
  console.log(`\n${report(rows)}`)
  if (rows.some((r) => r.over)) throw new Error('over budget. If the growth is wanted, raise packaging/budget.json in the same change and say why.')
} catch (error) {
  code = 1
  console.error(`measure: ${error.message}`)
} finally {
  await model.close()
  removeScratch(root)
}
process.exit(code)
