// assembleHostApp lays out an app at dir/omni.app as packaging does, from Electron's own
// bundle and the built out/main: the app in Resources/app, and omni Browser beside the
// app's program, each signed ad hoc, the browser under its own identifier. It is for
// driving omni Browser on this Mac without packaging: live-browser-host.mjs, and the
// driver's live tests (OMNI_TEST_APP_BROWSER). Run `npm run build` first.
import { execFileSync } from 'node:child_process'
import { cpSync, existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { join, resolve } from 'node:path'

const repo = resolve(import.meta.dirname, '../..')
const { HOST_EXECUTABLE } = createRequire(import.meta.url)('./browser-host.cjs')

export function assembleHostApp(dir) {
  if (!existsSync(join(repo, 'out/main/browserHost.js'))) throw new Error('run `npm run build` first')
  const version = JSON.parse(readFileSync(join(repo, 'package.json'), 'utf8')).version
  const app = join(dir, 'omni.app')
  execFileSync('/usr/bin/ditto', [join(repo, 'node_modules/electron/dist/Electron.app'), app])
  const res = join(app, 'Contents/Resources/app')
  mkdirSync(join(res, 'out'), { recursive: true })
  cpSync(join(repo, 'out/main'), join(res, 'out/main'), { recursive: true })
  writeFileSync(join(res, 'package.json'), JSON.stringify({ name: 'omni', version, main: 'out/main/entry.js' }))
  const main = join(app, 'Contents/MacOS/Electron')
  const host = join(app, 'Contents/MacOS', HOST_EXECUTABLE)
  cpSync(main, host)
  execFileSync('/usr/bin/codesign', ['--force', '-s', '-', '-i', HOST_EXECUTABLE, host], { stdio: 'ignore' })
  execFileSync('/usr/bin/codesign', ['--force', '-s', '-', app], { stdio: 'ignore' })
  return { app, main, host, version }
}
