// Fails unless a commit is on origin/main of a checkout. The release workflow asks it
// twice: of the tagged commit of this repository, and of the omni commit that
// packaging/omni.pin names, which the daemon inside the app is built from. A forge can
// serve a fork's commit by its id through the repository it was forked from, so a
// commit that checks out is not for that reason one of ours.
//   node scripts/on-main.mjs <commit> <checkout>
// The checkout needs main's whole history (fetch-depth: 0). In a shallow one a commit
// that is on main can't be shown to be, and is refused. Needs no network.
import { resolve } from 'node:path'
import { offMain } from './lib/on-main.mjs'

const [commit, repo] = process.argv.slice(2)
if (!commit || !repo) {
  console.error('usage: on-main.mjs <commit> <checkout>')
  process.exit(2)
}
const why = offMain(commit, resolve(repo))
if (why) {
  console.error(`::error::${why}`)
  process.exit(1)
}
console.log(`ok   ${commit} is on origin/main of ${repo}`)
