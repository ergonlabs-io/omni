import { basename, join } from 'node:path'

// The app's entry. The same app.asar runs two programs: the app itself (index.ts), and
// `omni Browser` (browserHost.ts), the Chromium the daemon's browser driver runs pages in.
// They are separate bundles and only one is ever loaded, so the browser's process never has
// the app's daemon client, preload or approval code in it, and the app never has a web
// page's.
//
// Which one runs is decided by the executable, not by a switch: `omni Browser` is its own
// Mach-O, signed under its own identifier, so the daemon's check for the signed app (one
// press for a browser step) can never take it for the app. Were the switch enough, the app's
// own binary could be started as a browser and carry the app's signature while it ran pages.
// So the app's binary given the browser's switch refuses to start at all.
//
// HOST_EXECUTABLE and HOST_SWITCH are browserHostRules', written out: an import shared with
// the browser's bundle would make the bundler join the two (browserHost.test.ts holds them
// equal).
const HOST_EXECUTABLE = 'omni Browser'
const HOST_SWITCH = '--omni-browser-host'

const isHost = basename(process.execPath) === HOST_EXECUTABLE
if (!isHost && process.argv.some((a) => a === HOST_SWITCH || a.startsWith(`${HOST_SWITCH}=`))) {
  process.stderr.write('omni: the app is not a browser; only omni Browser runs pages\n')
  process.exit(2)
}
// A required path rollup can't see, so each stays its own bundle.
require(join(__dirname, isHost ? 'browserHost.js' : 'index.js'))
