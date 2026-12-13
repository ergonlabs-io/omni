// Whether a commit is on origin/main of a checkout; scripts/on-main.mjs is the command.
import { execFileSync } from 'node:child_process'

// The full ref name, which no tag or local branch of the same name can stand in for.
const MAIN = 'refs/remotes/origin/main'

// Why the commit can't be released, or '' if it is on main.
export function offMain(commit, repo) {
  const git = (...args) => execFileSync('git', ['-C', repo, ...args], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }).trim()
  let id
  try {
    id = git('rev-parse', '--verify', '--quiet', `${commit}^{commit}`)
  } catch {
    return `${commit} is not a commit in ${repo}`
  }
  try {
    git('rev-parse', '--verify', '--quiet', MAIN)
  } catch {
    return `${repo} has no origin/main to check against`
  }
  try {
    git('merge-base', '--is-ancestor', id, MAIN)
  } catch {
    return `${id} is not on origin/main of ${repo}, so it can't be released`
  }
  return ''
}
