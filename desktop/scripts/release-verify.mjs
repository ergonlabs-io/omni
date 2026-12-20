// The release workflow's checks, run on a build, with no certificate needed:
//   npm run release:verify               build, then check
//   npm run release:verify -- --built    check what is in dist already
// It checks that what would be published is whole and consistent: the dmg to install from,
// the zip and latest-mac.yml the updater reads, a daemon that is the app's version and was
// built from this commit, and a signature that is what the build claims. It publishes nothing. OMNI_RELEASE=1 also
// demands a real signature, which is what the workflow sets for a tag.
import { execFileSync } from 'node:child_process'
import { existsSync, readdirSync, readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { archsFromEnv, hostArch } from './lib/archs.mjs'
import { KINDS, RESOURCE_DIR, archiveName, mismatch, pinned } from './lib/bundles.mjs'
import { notBuiltFrom } from './lib/built-from.mjs'
import { forbiddenIn } from './lib/entitlements.mjs'
import browserHost from './lib/browser-host.cjs'
import { wrongFuses } from './lib/fuses.mjs'
import { why } from './lib/why.mjs'

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..')
const dist = join(root, 'dist')
const release = process.env.OMNI_RELEASE === '1'
const version = JSON.parse(readFileSync(join(root, 'package.json'), 'utf8')).version
const omni = resolve(root, '..')
// The commit everything here is built from, the daemon included.
const head = execFileSync('git', ['-C', omni, 'rev-parse', 'HEAD']).toString().trim()
const fuses = createRequire(import.meta.url)('../electron-builder.config.cjs').electronFuses

let failures = 0
function check(what, ok, detail = '') {
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${what}${ok || !detail ? '' : `: ${detail}`}`)
  if (!ok) failures++
}
const tool = (cmd, args) => {
  try {
    return { ok: true, out: execFileSync(cmd, args, { stdio: ['ignore', 'pipe', 'pipe'] }).toString() }
  } catch (error) {
    return { ok: false, out: `${error.stdout ?? ''}${error.stderr ?? ''}` }
  }
}
// helpers are the app's helper apps, each signed on its own: what the daemon takes a
// press from must be the main app, but none of them may carry what lets a program in.
const helpers = (app) => {
  const dir = join(app, 'Contents/Frameworks')
  return (existsSync(dir) ? readdirSync(dir) : []).filter((name) => name.endsWith('.app')).map((name) => [name, join(dir, name)])
}
// codesign writes what it found to stderr.
const describe = (path) => {
  const r = execFileSync('/bin/sh', ['-c', `/usr/bin/codesign -dv --verbose=4 "${path}" 2>&1`]).toString()
  return r
}

if (!process.argv.includes('--built')) {
  console.log('== build')
  execFileSync('node', [join(root, 'scripts/package.mjs')], { cwd: root, stdio: 'inherit' })
}

const archs = archsFromEnv()
const esc = (text) => text.replaceAll('.', '\\.')

console.log(`\n== what would be published (${archs.join(', ')})`)
const files = existsSync(dist) ? readdirSync(dist) : []
const yml = files.includes('latest-mac.yml') ? readFileSync(join(dist, 'latest-mac.yml'), 'utf8') : ''
check('latest-mac.yml is there', yml !== '')
check('it announces this version', new RegExp(`^version: ${esc(version)}$`, 'm').test(yml), yml.split('\n')[0])
// One feed for every architecture: the updater reads this one file and picks the zip whose
// name says its architecture (arm64 files for Apple silicon, the others for Intel).
check('and the zip names carry the architecture, which is how the updater chooses', archs.every((a) => files.includes(`omni-${version}-${a}.zip`)), files.join(', '))

for (const arch of archs) {
  console.log(`\n== ${arch}`)
  const dmg = `omni-${version}-${arch}.dmg`
  const zip = `omni-${version}-${arch}.zip`
  check(`the dmg is named for ${version}`, files.includes(dmg), files.join(', '))
  check('there is a zip, which is what the updater downloads', files.includes(zip))
  check('and its blockmap', files.includes(`${zip}.blockmap`))
  check('the feed lists the zip with a hash', new RegExp(`url: ${esc(zip)}\\n\\s+sha512: \\S+`).test(yml))

  const app = join(dist, arch === 'arm64' ? 'mac-arm64' : 'mac', 'omni.app')
  check('the unpacked app is there', existsSync(app), app)
  const sidecar = join(app, 'Contents/Resources/bin/omni')
  check('the daemon is for this architecture', existsSync(sidecar) && tool('/usr/bin/file', ['-b', sidecar]).out.includes(arch === 'arm64' ? 'arm64' : 'x86_64'))
  const exe = join(app, 'Contents/MacOS/omni')
  check('so is the app', existsSync(exe) && tool('/usr/bin/file', ['-b', exe]).out.includes(arch === 'arm64' ? 'arm64' : 'x86_64'))
  if (arch === hostArch || tool('/usr/bin/arch', ['-x86_64', '/usr/bin/true']).ok) {
    const run = arch === hostArch ? tool(sidecar, ['--version']) : tool('/usr/bin/arch', ['-x86_64', sidecar, '--version'])
    const said = existsSync(sidecar) ? run.out.trim() : ''
    check('the daemon is the app’s version', said.startsWith(`omni ${version} (`), said || 'no daemon')
  } else {
    console.log('note this Mac can’t run Intel code (no Rosetta), so the Intel daemon’s version is not read here')
  }
  // Built without the paths of the machine that built it.
  const built = tool('go', ['version', '-m', sidecar])
  check('the daemon was built with -trimpath', /\sbuild\s+-trimpath=true$/m.test(built.out), built.ok ? 'no -trimpath in its build settings' : 'go version -m failed')
  // The app and the daemon are one repository: the daemon inside is the commit being
  // released. In CI, which builds from a clean checkout, it must be that commit exactly; on
  // a laptop a tree with changes in it is allowed, and said.
  const from = built.ok ? notBuiltFrom(built.out, head, { dirtyOk: !process.env.CI }) : 'go version -m failed'
  check(`the daemon was built from this commit (${head.slice(0, 12)})`, !from, from)
  let wrong
  try {
    wrong = (await wrongFuses(app, fuses)).join('; ')
  } catch (error) {
    wrong = why(error)
  }
  check('the Electron fuses are as the build asks', !wrong, wrong)
  // The archives the daemon installs on first start, with no network. A release has to
  // carry both, each the one the omni checkout it was built from pins.
  for (const kind of KINDS) {
    const file = join(app, 'Contents/Resources', RESOURCE_DIR, archiveName(kind, arch))
    let wrong
    try {
      wrong = await mismatch(file, pinned(omni, kind, arch))
    } catch (error) {
      wrong = why(error)
    }
    check(`it carries the pinned ${kind}`, !wrong, wrong)
  }
  const feed = join(app, 'Contents/Resources/app-update.yml')
  const feedText = existsSync(feed) ? readFileSync(feed, 'utf8') : ''
  check('the app knows where to look for updates', /provider: github/.test(feedText) && /^repo: omni$/m.test(feedText), feedText.trim())
  // omni Browser runs web pages. It must be its own program, never mistaken for the app by
  // the daemon's signed-app check, and the app must claim no web addresses, so the person's
  // links from other apps never open in it (scripts/lib/browser-host.cjs).
  const host = join(app, 'Contents/MacOS', browserHost.HOST_EXECUTABLE)
  check('omni Browser is there, for this architecture', existsSync(host) && tool('/usr/bin/file', ['-b', host]).out.includes(arch === 'arm64' ? 'arm64' : 'x86_64'))
  const hostSig = existsSync(host) ? describe(host) : ''
  const hostID = (/^Identifier=(.+)$/m.exec(hostSig) ?? [])[1] ?? ''
  check('omni Browser is not signed as the app', hostID !== '' && hostID !== browserHost.APP_IDENTIFIER, hostID || 'no identifier')
  const hash = (text) => (/^CDHash=(\S+)$/m.exec(text) ?? [])[1] ?? ''
  check('and its code hash is not the app’s', hash(hostSig) !== '' && hash(hostSig) !== hash(describe(exe)))
  const urls = tool('/usr/libexec/PlistBuddy', ['-c', 'Print :CFBundleURLTypes', join(app, 'Contents/Info.plist')])
  check('the app claims no web addresses', !urls.ok || !/\b(https?)\b/.test(urls.out), urls.out.trim())
  const plist = tool('/usr/libexec/PlistBuddy', ['-c', 'Print :CFBundleShortVersionString', join(app, 'Contents/Info.plist')])
  check('the app says it is that version', plist.out.trim() === version, plist.out.trim())

  console.log(`\n== signature (${arch})`)
  const sig = describe(app)
  // Ad hoc too: a program in the bundle that isn't signed is what codesign refuses.
  check('the seal holds, daemon and omni Browser included', tool('/usr/bin/codesign', ['--verify', '--deep', '--strict', app]).ok)
  const adhoc = /Signature=adhoc/.test(sig) || /TeamIdentifier=not set/.test(sig)
  if (adhoc) {
    console.log('note ad-hoc signed: it runs on this Mac, and it has updates turned off. That is right without a certificate.')
    check('a release is not ad-hoc', !release, 'OMNI_RELEASE=1 needs a Developer ID signature')
  } else {
    check('signed with a Developer ID', /Authority=Developer ID Application:/.test(sig))
    check('with the hardened runtime', /flags=0x[0-9a-f]+\([^)]*runtime/.test(sig))
    // The daemon takes this app's own press as the yes for a browser step only from an
    // app no other program can run code in or attach to (scripts/lib/entitlements.mjs).
    for (const [what, path] of [['the app', app], ['the daemon', sidecar], ['omni Browser', host], ...helpers(app)]) {
      const ents = tool('/bin/sh', ['-c', `/usr/bin/codesign -d --entitlements - --xml "${path}" 2>/dev/null`])
      const found = ents.ok ? forbiddenIn(ents.out) : ['codesign could not read them']
      check(`${what} has no entitlement that lets another program in`, found.length === 0, found.join(', '))
    }
    check('the daemon has the same team', (/TeamIdentifier=(\S+)/.exec(describe(sidecar)) ?? [])[1] === (/TeamIdentifier=(\S+)/.exec(sig) ?? [])[1])
    check('Gatekeeper accepts it', tool('/usr/sbin/spctl', ['--assess', '--type', 'execute', app]).ok)
    check('the notarization ticket is stapled', tool('/usr/bin/xcrun', ['stapler', 'validate', app]).ok)
  }
}

console.log(failures ? `\n${failures} failed` : '\nall passed')
process.exit(failures ? 1 : 0)
