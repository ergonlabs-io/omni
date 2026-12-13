// Fails when packaging/omni.pin is too old. The pin is the daemon CI tests and releases
// ship, and a pin left behind means the app is built and tested against a daemon nobody
// runs any more.
//   npm run pin-age
// OMNI_SRC points at the omni checkout (default ../omni), which must hold the pinned
// commit; CI checks exactly that commit out. OMNI_PIN_MAX_DAYS changes the limit, for a
// release branch that means to stay on an older daemon. Needs no network.
import { execFileSync } from 'node:child_process'
import { readFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

export const MAX_DAYS = 21
const DAY_MS = 24 * 60 * 60 * 1000

const repo = resolve(dirname(fileURLToPath(import.meta.url)), '..')
const omni = resolve(repo, process.env.OMNI_SRC ?? '../omni')
const pin = readFileSync(join(repo, 'packaging/omni.pin'), 'utf8').trim()
const max = Number(process.env.OMNI_PIN_MAX_DAYS ?? MAX_DAYS)

const git = (...args) => execFileSync('git', ['-C', omni, ...args], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }).trim()

let when
try {
  when = new Date(git('show', '-s', '--format=%cI', `${pin}^{commit}`))
} catch {
  console.error(`pin-age: the pinned commit ${pin.slice(0, 12)} isn't in ${omni}. Fetch it, or set OMNI_SRC to a checkout that has it.`)
  process.exit(1)
}
const days = Math.floor((Date.now() - when.getTime()) / DAY_MS)

// How far behind omni's main it is, when this checkout knows main. Only said, not gated:
// CI's checkout is the pinned commit alone.
let behind = ''
for (const main of ['main', 'origin/main']) {
  try {
    const n = Number(git('rev-list', '--count', `${pin}..${main}`))
    behind = `, ${n} commit${n === 1 ? '' : 's'} behind ${main}`
    break
  } catch {}
}

const line = `omni pin ${pin.slice(0, 12)} is from ${when.toISOString().slice(0, 10)}, ${days} day${days === 1 ? '' : 's'} old${behind}`
if (!Number.isFinite(max) || days > max) {
  console.error(`pin-age: ${line}, over the limit of ${max} days. Move packaging/omni.pin to a current omni commit, then run npm run ci.`)
  process.exit(1)
}
console.log(`ok   ${line} (limit ${max} days)`)
