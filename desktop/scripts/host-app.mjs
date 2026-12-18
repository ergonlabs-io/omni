// Lays out omni.app in a folder, with omni Browser in it (lib/host-app.mjs), and prints
// the browser's path and the app's version, tab-separated, for the driver's live tests:
//   OMNI_TEST_APP_BROWSER="$(node scripts/host-app.mjs <dir>)" go test ./internal/mcp -run Browser
import { assembleHostApp } from './lib/host-app.mjs'

const [dir] = process.argv.slice(2)
if (!dir) throw new Error('usage: host-app.mjs <dir>')
const { host, version } = assembleHostApp(dir)
process.stdout.write(`${host}\t${version}\n`)
