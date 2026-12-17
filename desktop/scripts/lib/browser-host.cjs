// omni Browser: the Chromium the daemon's browser driver runs pages in, shipped inside the
// app (src/main/browserHost.ts says what it runs). It is a copy of the app's own Electron
// stub, put beside it in Contents/MacOS: Chromium's sandbox finds its helpers only from
// there. Signed inside-out with the rest, it gets codesign's identifier for a loose program,
// its file name, so its code directory hash is never the app's, and the daemon's check for
// the signed app (internal/appsig) refuses it. release-verify holds all of that.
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
  copyFileSync(stub, join(app, 'Contents/MacOS', HOST_EXECUTABLE))
}

module.exports = { addHost, HOST_EXECUTABLE, APP_IDENTIFIER }
