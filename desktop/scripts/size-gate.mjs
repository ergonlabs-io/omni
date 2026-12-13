// The size half of packaging/budget.json, for every architecture in dist: the dmg a person
// downloads and the app they install (dist/mac*/omni.app is the app the dmg holds). Needs
// no window, no Rosetta and no network, so it runs on any CI runner after npm run package.
// Idle memory needs the app running, which this does not do: npm run measure does, on this
// Mac's architecture, and the release workflow runs it. Exits nonzero if anything is over.
import { execFileSync } from 'node:child_process'
import { existsSync, readFileSync, readdirSync, statSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { ALL } from './lib/archs.mjs'
import { overBudget, report } from './lib/budget.mjs'

const repo = resolve(dirname(fileURLToPath(import.meta.url)), '..')
const dist = join(repo, 'dist')
const budget = JSON.parse(readFileSync(join(repo, 'packaging/budget.json'), 'utf8'))
const version = JSON.parse(readFileSync(join(repo, 'package.json'), 'utf8')).version
const files = existsSync(dist) ? readdirSync(dist) : []
const dirOf = { arm64: 'mac-arm64', x64: 'mac' }

const wanted = process.env.OMNI_ARCHS ? process.env.OMNI_ARCHS.split(',') : ALL.filter((a) => files.includes(`omni-${version}-${a}.dmg`))
if (!wanted.length) {
  console.error('size-gate: no dmg in dist. Run npm run package first.')
  process.exit(1)
}

let failed = false
for (const arch of wanted) {
  const dmg = join(dist, `omni-${version}-${arch}.dmg`)
  const app = join(dist, dirOf[arch], 'omni.app')
  if (!existsSync(dmg) || !existsSync(app)) {
    console.error(`size-gate: ${arch}: no ${existsSync(dmg) ? app : dmg}`)
    failed = true
    continue
  }
  const du = Number(execFileSync('du', ['-sk', app]).toString().split('\t')[0]) * 1024
  const line = { dmgMB: Math.round(statSync(dmg).size / 1e5) / 10, appMB: Math.round(du / 1e5) / 10 }
  const rows = overBudget(line, budget, { only: ['dmgMB', 'installMB'] })
  console.log(`${arch}:\n${report(rows).replace(/^/gm, '  ')}`)
  if (rows.some((r) => r.over)) failed = true
}
if (failed) {
  console.error('\nsize-gate: over budget. If the growth is wanted, raise packaging/budget.json in the same change and say why.')
  process.exit(1)
}
