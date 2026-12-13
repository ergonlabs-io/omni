import { execFileSync } from 'node:child_process'
import { mkdtempSync, readFileSync, rmSync, symlinkSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { load } from 'js-yaml'
import { expect, it } from 'vitest'
import { fileURLToPath } from 'node:url'
import { offMain } from './lib/on-main.mjs'

it('checks the daemon pin age before the release build', () => {
  const workflow = load(readFileSync(new URL('../.github/workflows/release.yml', import.meta.url), 'utf8'))
  const steps = workflow.jobs.build.steps
  const pin = steps.findIndex((step) => step.run === 'npm run pin-age')
  const build = steps.findIndex((step) => step.run === 'npm run check')
  expect(pin).toBeGreaterThanOrEqual(0)
  expect(build).toBeGreaterThan(pin)
  expect(steps.findIndex((step) => step.run?.includes('npm run build'))).toBeGreaterThan(pin)
  const manifest = JSON.parse(readFileSync(new URL('../package.json', import.meta.url), 'utf8'))
  expect(manifest.scripts['pin-age']).toBe('node scripts/pin-age.mjs')
})

const releaseSteps = () => load(readFileSync(new URL('../.github/workflows/release.yml', import.meta.url), 'utf8')).jobs.build.steps

it('refuses a tag or an omni pin that is not on main, before anything from it runs', () => {
  const steps = releaseSteps()
  const at = (run) => steps.findIndex((step) => step.run === run)
  const tag = at('node scripts/on-main.mjs HEAD .')
  const pin = at('node scripts/on-main.mjs "$OMNI_COMMIT" ../omni')
  expect(tag).toBeGreaterThanOrEqual(0)
  // A tag, and a manual run that would sign. The signing step says which that is.
  expect(steps[tag].if).toBe("github.event_name == 'push' || steps.signing.outputs.signed == 'true'")
  expect(tag).toBeGreaterThan(steps.findIndex((step) => step.id === 'signing'))
  expect(tag).toBeLessThan(steps.findIndex((step) => step.run === 'npm run package'))
  expect(pin).toBeGreaterThanOrEqual(0)
  expect(steps[pin].if).toBeUndefined()
  const omni = steps.findIndex((step) => step.with?.repository === 'ergonlabs-io/omni')
  expect(pin).toBeGreaterThan(omni)
  expect(steps.findIndex((step) => step.run?.includes('../omni/clients/ts'))).toBeGreaterThan(pin)
  expect(steps.findIndex((step) => step.run === 'npm run package')).toBeGreaterThan(pin)
  // Both checkouts carry main's history, which the check reads.
  for (const step of steps.filter((s) => s.uses?.startsWith('actions/checkout@'))) expect(step.with['fetch-depth']).toBe(0)
})

it('tells a commit on main from one that is not', () => {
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
