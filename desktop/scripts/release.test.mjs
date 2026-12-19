import { execFileSync } from 'node:child_process'
import { mkdtempSync, readFileSync, rmSync, symlinkSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { load } from 'js-yaml'
import { expect, it } from 'vitest'
import { fileURLToPath } from 'node:url'
import { offMain } from './lib/on-main.mjs'

const workflow = (name) => load(readFileSync(new URL(`../../.github/workflows/${name}`, import.meta.url), 'utf8'))
const releaseSteps = () => workflow('desktop-release.yml').jobs.build.steps

it('refuses a tag that is not on main, before anything from it runs', () => {
  const steps = releaseSteps()
  const at = (run) => steps.findIndex((step) => step.run === run)
  const tag = at('node scripts/on-main.mjs HEAD ..')
  expect(tag).toBeGreaterThanOrEqual(0)
  // A tag, and a manual run that would sign. The signing step says which that is.
  expect(steps[tag].if).toBe("github.event_name == 'push' || steps.signing.outputs.signed == 'true'")
  expect(tag).toBeGreaterThan(steps.findIndex((step) => step.id === 'signing'))
  // Before any npm or Go code from the commit runs.
  expect(tag).toBeLessThan(steps.findIndex((step) => step.run?.includes('npm ci')))
  expect(tag).toBeLessThan(steps.findIndex((step) => step.run === 'npm run package'))
  // One checkout, of this commit, with main's history, which the check reads. The daemon
  // and the client are built from it: no second repository, no pin.
  const checkouts = steps.filter((s) => s.uses?.startsWith('actions/checkout@'))
  expect(checkouts).toHaveLength(1)
  expect(checkouts[0].with.repository).toBeUndefined()
  expect(checkouts[0].with.ref).toBeUndefined()
  expect(checkouts[0].with['fetch-depth']).toBe(0)
  expect(JSON.stringify(steps)).not.toMatch(/OMNI_SRC|omni\.pin|pin-age|OMNI_CHECKOUT_TOKEN/)
  // And release:verify, which checks the daemon inside was built from this commit, runs on
  // what was packaged.
  expect(steps.findIndex((s) => s.run === 'npm run release:verify -- --built')).toBeGreaterThan(steps.findIndex((s) => s.run === 'npm run package'))
})

it('releases the app from desktop-v* tags and the command line from v* tags, never both', () => {
  const app = workflow('desktop-release.yml').on.push.tags
  const cli = workflow('release.yml').on.push.tags
  // GitHub matches a tag filter against the whole tag name.
  const matches = (filters, tag) => filters.some((f) => new RegExp(`^${f.replaceAll('.', '\\.').replaceAll('*', '.*')}$`).test(tag))
  for (const tag of ['desktop-v1.0.0', 'desktop-v1.0.1-rc.1']) {
    expect(matches(app, tag)).toBe(true)
    expect(matches(cli, tag)).toBe(false)
  }
  for (const tag of ['v1.0.0', 'v1.0.1-rc.1']) {
    expect(matches(cli, tag)).toBe(true)
    expect(matches(app, tag)).toBe(false)
  }
  // The command line keeps the repository's "latest" release, which install.sh resolves;
  // an app release never takes it.
  const publish = JSON.stringify(workflow('desktop-release.yml').jobs.publish.steps)
  expect(publish.match(/gh release create/g)).toHaveLength(2)
  expect(publish.match(/--latest=false/g)).toHaveLength(4)
  expect(publish).not.toMatch(/--latest(?!=false)/)
})

it('lets exactly the tag UNSIGNED_RELEASE names out unsigned, and only a published one', () => {
  const signing = releaseSteps().find((s) => s.id === 'signing')
  expect(signing.env.UNSIGNED_RELEASE).toBe('${{ vars.UNSIGNED_RELEASE }}')
  expect(signing.run).toContain('[ "$PUBLISH" = true ] && [ "$UNSIGNED_RELEASE" = "$TAG" ]')
})

// It runs a dozen git commands on real repositories, which takes several seconds on a busy
// Mac: more room than vitest's default 5 s.
it('tells a commit on main from one that is not', { timeout: 30_000 }, () => {
  const root = mkdtempSync(join(tmpdir(), 'on-main-'))
  try {
    const env = { ...process.env, GIT_CONFIG_GLOBAL: '/dev/null', GIT_CONFIG_NOSYSTEM: '1' }
    const git = (dir, ...args) =>
      execFileSync('git', ['-C', dir, '-c', 'user.name=t', '-c', 'user.email=t@example.com', ...args], { env, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }).trim()
    const origin = join(root, 'origin')
    const clone = join(root, 'clone')
    git(root, 'init', '-q', '-b', 'main', origin)
    git(origin, 'commit', '-q', '--allow-empty', '-m', 'first')
    const first = git(origin, 'rev-parse', 'HEAD')
    git(origin, 'commit', '-q', '--allow-empty', '-m', 'second')
    git(origin, 'switch', '-q', '-c', 'side')
    git(origin, 'commit', '-q', '--allow-empty', '-m', 'never merged')
    const side = git(origin, 'rev-parse', 'HEAD')
    git(root, 'clone', '-q', origin, clone)
    // Names that could be taken for main's, pointing off it.
    git(clone, 'tag', 'origin/main', side)
    git(clone, 'branch', 'origin/main', side)

    expect(offMain(first, clone)).toBe('')
    expect(offMain(side, clone)).toContain('is not on origin/main')
    expect(offMain('0'.repeat(40), clone)).toContain('is not a commit')
    expect(offMain(first, origin)).toContain('has no origin/main')
    // Run as the workflow runs it.
    const script = fileURLToPath(new URL('./on-main.mjs', import.meta.url))
    // And through links, to the script and to the folder it is in: a command that
    // took itself for imported would exit 0 having checked nothing.
    symlinkSync(script, join(root, 'linked.mjs'))
    symlinkSync(join(script, '..'), join(root, 'linked'))
    for (const path of [script, join(root, 'linked.mjs'), join(root, 'linked', 'on-main.mjs')]) {
      const run = (commit) => execFileSync('node', [path, commit, clone], { env, encoding: 'utf8', stdio: 'pipe' })
      expect(run(first)).toContain('is on origin/main')
      expect(() => run(side)).toThrow()
    }
  } finally {
    rmSync(root, { recursive: true, force: true })
  }
})
