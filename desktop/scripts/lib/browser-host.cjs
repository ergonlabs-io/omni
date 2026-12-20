// omni Browser: the Chromium the daemon's browser driver runs pages in, shipped inside the
// app (src/main/browserHost.ts says what it runs). It is a copy of the app's own Electron
// stub, put beside it in Contents/MacOS: Chromium's sandbox finds its helpers only from
// there. Signed inside-out with the rest, it gets codesign's identifier for a loose program,
// its file name, so its code directory hash is never the app's, and the daemon's check for
// the signed app (internal/appsig) refuses it. release-verify holds all of that.
//
// The copy is signed ad hoc as it is put there. osx-sign signs Contents/MacOS/omni before
// it (they are as deep, and "omni" sorts first), and codesign refuses to sign a bundle's
// main program while another program beside it is not signed at all. An arm64 stub keeps
// the linker's ad-hoc signature, an x64 one has none. osx-sign then signs the copy again
// as it does the rest, with the build's identity, and the app last, so what ships is
// signed as before.
const { execFileSync } = require('node:child_process')
const { copyFileSync, existsSync } = require('node:fs')
const { join } = require('node:path')

const HOST_EXECUTABLE = 'omni Browser'
// What the daemon's signed-app check looks for. The browser must never be signed as this.
const APP_IDENTIFIER = 'io.ergonlabs.omni.desktop'

// addHost is electron-builder's afterPack hook: it runs before anything is signed.
function addHost(context) {
  if (context.electronPlatformName !== 'darwin') return
  const app = join(context.appOutDir, `${context.packager.appInfo.productFilename}.app`)
  const stub = join(app, 'Contents/MacOS', context.packager.appInfo.productFilename)
  if (!existsSync(stub)) throw new Error(`browser-host: no app executable at ${stub}`)
  const host = join(app, 'Contents/MacOS', HOST_EXECUTABLE)
  copyFileSync(stub, host)
  // No --identifier: codesign names a loose program by its file name, never the app's.
  execFileSync('/usr/bin/codesign', ['--sign', '-', '--force', host], { stdio: 'inherit' })
}

module.exports = { addHost, HOST_EXECUTABLE, APP_IDENTIFIER }
