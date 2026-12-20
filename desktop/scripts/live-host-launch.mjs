// omni Browser is a program in the app's own bundle, so LaunchServices knows it by the
// app's bundle identifier: while it runs, opening omni (the Finder, the Dock, Spotlight,
// `open`) reaches it instead of the app. The host passes such an open on to the app's own
// program (browserHost.ts, relay). This checks that live, on an app laid out as packaging
// does (lib/host-app.mjs), with two changes so nothing of omni's starts: the app's own
// program is a stub that leaves a mark, and the bundle has a throwaway identifier, which
// is registered with LaunchServices for the run and unregistered after.
// Run `npm run build` first, and `make browser-driver` in omni for Playwright.
//   node scripts/live-host-launch.mjs <browser-driver-dir>
import { chmodSync, existsSync, rmSync, writeFileSync } from 'node:fs'
import { spawnSync } from 'node:child_process'
import { createServer } from 'node:http'
import { createRequire } from 'node:module'
import { join, resolve } from 'node:path'
import { assembleHostApp } from './lib/host-app.mjs'
import { removeScratch, scratchRoot, sleep } from './lib/scratch.mjs'

const [driverDir] = process.argv.slice(2)
if (!driverDir) throw new Error('usage: live-host-launch.mjs <browser-driver-dir>')
const { chromium } = createRequire(join(resolve(driverDir), 'package.json'))('playwright-core')
const LSREGISTER = '/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister'

let failed = 0
const check = (ok, what, detail = '') => {
  if (!ok) failed++
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${what}${ok || detail === '' ? '' : `: ${detail}`}`)
}

const root = scratchRoot('omni-launch-')
const { app, main, host } = assembleHostApp(root)
const id = `io.ergonlabs.omni.livetest${process.pid}`
const mark = join(root, 'the-app-ran')
const opened = async () => {
  for (let i = 0; i < 40 && !existsSync(mark); i++) await sleep(100)
  const ran = existsSync(mark)
  rmSync(mark, { force: true })
  return ran
}
spawnSync('/usr/bin/plutil', ['-replace', 'CFBundleIdentifier', '-string', id, join(app, 'Contents/Info.plist')])
writeFileSync(main, `#!/bin/sh\necho ran >> '${mark}'\n`)
chmodSync(main, 0o755)
spawnSync('/usr/bin/codesign', ['--force', '-s', '-', '-i', 'omni Browser', host])
spawnSync('/usr/bin/codesign', ['--force', '-s', '-', app])
spawnSync(LSREGISTER, ['-f', app])
const proxy = createServer((_q, r) => r.end('x'))
let ctx
try {
  await new Promise((done) => proxy.listen(0, '127.0.0.1', done))
  spawnSync('/usr/bin/open', [app])
  check(await opened(), 'opening the app starts its own program')
  ctx = await chromium.launchPersistentContext(join(root, 'profile'), {
    executablePath: host,
    headless: true,
    chromiumSandbox: true,
    args: ['--omni-browser-host', '--disable-quic'],
    proxy: { server: `http://127.0.0.1:${proxy.address().port}`, bypass: '<-loopback>' },
    env: { PATH: '/usr/bin:/bin', HOME: root },
    timeout: 30_000,
  })
  await sleep(1_500)
  check(!(await opened()), 'the browser starting opens nothing')
  const asked = spawnSync('/usr/bin/lsappinfo', ['find', `bundleid=${id}`], { encoding: 'utf8' }).stdout.trim()
  check(asked !== '', 'LaunchServices knows the running browser by the app’s identifier', asked)
  spawnSync('/usr/bin/open', [app])
  check(await opened(), 'with the browser running, opening the app still starts its own program')
  check(ctx.pages().length > 0, 'and the browser runs on')
} catch (e) {
  check(false, 'the drive finished', e.stack)
} finally {
  if (ctx) await Promise.race([ctx.close(), sleep(5_000)])
  spawnSync('/usr/bin/pkill', ['-f', root])
  spawnSync(LSREGISTER, ['-u', app])
  proxy.close()
  removeScratch(root)
}
console.log(failed ? `${failed} FAILED` : 'all passed')
process.exit(failed ? 1 : 0)
