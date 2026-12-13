// Builds dist/omni-<version>-<arch>.dmg and .zip: the app, with the daemon from the omni
// checkout next to this one inside it. OMNI_SRC points at a different checkout.
//
// OMNI_ARCHS picks the architectures (see scripts/lib/archs.mjs): this Mac's by default,
// "all" for arm64 and x64. Each gets its own app and its own daemon, built for it, and one
// latest-mac.yml names both zips, so the updater can take the right one.
//
// The daemon is stamped with this app's version, so the two always match, whatever the
// checkout is at. OMNI_RELEASE=1 is what the release workflow sets: it refuses to build
// anything that isn't signed and notarized, because an ad-hoc build can't be updated.
import { execFileSync } from 'node:child_process'
import { copyFileSync, existsSync, mkdirSync, readdirSync, readFileSync, realpathSync, rmSync, statSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { archsFromEnv, goArch, hostArch } from './lib/archs.mjs'
import { KINDS, TARGET, archiveName, builtArchive, mb, mismatch, pinned, platformOf } from './lib/bundles.mjs'
import { stageDaemonNotices } from './third-party-notices.mjs'

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..')
const omni = resolve(root, process.env.OMNI_SRC ?? '../omni')
const archs = archsFromEnv()
const sidecarFor = (arch) => join(root, 'dist/sidecar', arch, 'omni')

const version = JSON.parse(readFileSync(join(root, 'package.json'), 'utf8')).version
const release = process.env.OMNI_RELEASE === '1'
// OMNI_NO_BUNDLES=1 packages without the document engine and browser driver, for a quick
// local build: the app then can't open Office files or drive a browser until
// `omni setup` installs them. A release always carries them.
const noBundles = process.env.OMNI_NO_BUNDLES === '1'
const bundlesFor = (arch) => join(root, 'dist/bundles', arch)

const run = (cmd, args, opts = {}) => execFileSync(cmd, args, { cwd: root, stdio: 'inherit', ...opts })
const step = (text) => console.log(`\n== ${text}`)

if (process.platform !== 'darwin') {
  console.error('package: only macOS is built today')
  process.exit(1)
}
if (!existsSync(join(omni, 'cmd/omni'))) {
  console.error(`package: no omni checkout at ${omni}. Set OMNI_SRC.`)
  process.exit(1)
}

if (release) {
  const e = process.env
  const missing = []
  if (!e.CSC_LINK && !e.CSC_NAME) missing.push('CSC_LINK (and CSC_KEY_PASSWORD)')
  if (!(e.APPLE_API_KEY && e.APPLE_API_KEY_ID && e.APPLE_API_ISSUER) && !(e.APPLE_ID && e.APPLE_APP_SPECIFIC_PASSWORD && e.APPLE_TEAM_ID)) {
    missing.push('APPLE_API_KEY, APPLE_API_KEY_ID and APPLE_API_ISSUER')
  }
  if (missing.length) {
    console.error(`package: a release has to be signed and notarized, and these aren't set: ${missing.join('; ')}. See the README.`)
    process.exit(1)
  }
}

if (release && noBundles) {
  console.error('package: a release carries the document engine and the browser driver, so OMNI_NO_BUNDLES can\'t be set with OMNI_RELEASE.')
  process.exit(1)
}

// A run that gets refused below must not leave an older dmg to be verified by mistake.
rmSync(join(root, 'dist'), { recursive: true, force: true })

// The client inside the app has to speak the protocol of the daemon beside it.
const client = realpathSync(join(root, 'node_modules/@ergonlabs/omni-client'))
step(`client from ${client}`)
run('npm', ['run', 'build'], { cwd: client })

step(`daemon from ${omni}, for ${archs.join(' and ')}`)
// The commit date, not today's, so building the same commit twice gives the same daemon.
const git = (...args) => execFileSync('git', ['-C', omni, ...args]).toString().trim()
const commit = git('rev-parse', '--short', 'HEAD')
const date = git('log', '-1', '--format=%cd', '--date=format:%Y-%m-%d')
for (const arch of archs) {
  const out = sidecarFor(arch)
  // -trimpath keeps this machine's folder names out of the binary people get.
  const goflags = [process.env.GOFLAGS, '-trimpath'].filter(Boolean).join(' ')
  run('make', ['-C', omni, 'build', `VERSION=v${version}`, `COMMIT=${commit}`, `DATE=${date}`], {
    env: { ...process.env, CGO_ENABLED: '0', GOOS: 'darwin', GOARCH: goArch(arch), GOFLAGS: goflags },
  })
  mkdirSync(dirname(out), { recursive: true })
  copyFileSync(join(omni, 'bin/omni'), out)
  stageDaemonNotices(omni, dirname(out))
  const kind = execFileSync('file', ['-b', out]).toString()
  if (!kind.includes(arch === 'arm64' ? 'arm64' : 'x86_64')) {
    console.error(`package: the ${arch} daemon is "${kind.trim()}"`)
    process.exit(1)
  }
  if (arch === hostArch) {
    const reported = execFileSync(out, ['--version']).toString().trim()
    console.log(`${arch}: ${reported}`)
    if (!reported.startsWith(`omni ${version} (`)) {
      console.error(`package: the daemon says "${reported}", and it has to be ${version}, the app's version.`)
      process.exit(1)
    }
  } else {
    // This Mac can't run it. It was built with the same version flags, and release:verify
    // runs it where it can.
    console.log(`${arch}: built (${kind.trim()}); not run on this ${hostArch} Mac`)
  }
}

// Built from the pins in the same omni checkout, so they are the ones this daemon was
// compiled to accept. The first build fetches Node and the pinned npm packages (about
// 200 MB, from nodejs.org and registry.npmjs.org, checked by hash); omni's dist/ keeps
// them, and an archive there that already matches its pin isn't built again. The builder fails on any byte that isn't pinned, and each archive
// is checked against the pin again here.
step(noBundles ? 'bundles: skipped (OMNI_NO_BUNDLES=1)' : `document engine and browser driver from ${omni}`)
for (const arch of archs) {
  mkdirSync(bundlesFor(arch), { recursive: true })
  if (noBundles) continue
  // An archive already built and matching its pin is used as it is; the build runs
  // only for what isn't, so a second package fetches nothing.
  const stale = new Set()
  for (const kind of KINDS) if (await mismatch(builtArchive(omni, kind, arch), pinned(omni, kind, arch))) stale.add(TARGET[kind])
  for (const target of stale) run('make', ['-C', omni, target, `PLATFORM=${platformOf(arch)}`, 'PINS='])
  for (const kind of KINDS) {
    const from = builtArchive(omni, kind, arch)
    const pin = pinned(omni, kind, arch)
    const wrong = await mismatch(from, pin)
    if (wrong) {
      console.error(`package: ${wrong}. The app would ship a ${kind} its daemon refuses.`)
      process.exit(1)
    }
    copyFileSync(from, join(bundlesFor(arch), archiveName(kind, arch)))
    console.log(`${arch}: ${archiveName(kind, arch)}, ${mb(pin.size)}, the pinned one`)
  }
}

step('a daemon start makes no model call')
// Only this Mac's daemon can be started here; the other is the same source and flags.
const sidecar = sidecarFor(hostArch)
if (existsSync(sidecar)) {
  // Imported only now, because this needs the client built above.
  const { startMakesNoModelCall } = await import('./lib/no-spend.mjs')
  const calls = await startMakesNoModelCall(sidecar)
  if (calls !== 0) {
    console.error(`package: this daemon made ${calls} model call(s) on its own when it started, so it can't ship.`)
    process.exit(1)
  }
  console.log('no calls')
} else {
  console.log(`not run: this build has no ${hostArch} daemon, which is the only kind this Mac can start`)
}

step('app')
run('npm', ['run', 'build'])
// node_modules/electron is this Mac's Electron, so it can stand in for the download only
// when this Mac's is the only one wanted (electron-builder.config.cjs reads this).
const onlyHost = archs.length === 1 && archs[0] === hostArch
run('npx', ['electron-builder', '--mac', ...archs.map((a) => `--${a}`), '--publish', 'never', '--config', 'electron-builder.config.cjs'], {
  env: { ...process.env, ...(onlyHost ? { OMNI_LOCAL_ELECTRON: '1' } : {}) },
})

for (const name of readdirSync(join(root, 'dist'))) {
  if (name.endsWith('.dmg') || name.endsWith('.zip')) console.log(`\n${join('dist', name)}: ${(statSync(join(root, 'dist', name)).size / 1e6).toFixed(1)} MB`)
}
