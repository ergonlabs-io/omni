import { execFile } from 'node:child_process'
import { mkdtemp, readdir, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { app, BrowserWindow, dialog, Menu, MenuItem } from 'electron'
import { autoUpdater, type UpdateDownloadedEvent } from 'electron-updater'
import { refreshDeps } from './sidecar'
import { AppReleasesProvider } from './updateFeed'
import { parseSignature, type Run, updatesOff, verifyUpdate } from './signing'

// Updates come from the app's GitHub Releases (updateFeed.ts). Nothing is applied
// without two things: the update is signed by the Developer ID that signed this copy
// (signing.ts), and the person says yes. A copy signed ad hoc can't tell a real update
// from a fake one, so for it updates are off, and the menu says why.

const FIRST_CHECK_MS = 15_000
const EVERY_MS = 6 * 60 * 60 * 1000
const BUSY_RETRY_MS = 60_000

const run: Run = (command, args) =>
  new Promise((done) => {
    execFile(command, args, { timeout: 120_000, maxBuffer: 8 << 20 }, (error, stdout, stderr) => {
      done({ ok: !error, output: `${stdout}${stderr}` })
    })
  })

// The app bundle is three folders above the executable: omni.app/Contents/MacOS/omni.
const bundle = () => resolve(app.getPath('exe'), '../../..')

async function unpack(zip: string) {
  const dir = await mkdtemp(join(tmpdir(), 'omni-update-'))
  const out = await run('/usr/bin/ditto', ['-x', '-k', zip, dir])
  if (!out.ok) {
    await rm(dir, { recursive: true, force: true })
    throw new Error(out.output.trim() || 'ditto failed')
  }
  const found = (await readdir(dir)).find((n) => n.endsWith('.app'))
  if (!found) {
    await rm(dir, { recursive: true, force: true })
    throw new Error('no app inside')
  }
  return { app: join(dir, found), remove: () => rm(dir, { recursive: true, force: true }) }
}

type Ready = { version: string }

let off: string | undefined // why updates are off, when they are
let ready: Ready | undefined // verified, downloaded, and waiting for a yes
let refused: string | undefined // the last update that failed the check, and why
let declined: string | undefined // the version the person said Later to, this launch
let manual = false // the person asked, so answers go on screen
let offering = false
let checkedAt = 0

const window = () => BrowserWindow.getAllWindows()[0]
const say = (options: Electron.MessageBoxOptions) => (window() ? dialog.showMessageBox(window() as BrowserWindow, options) : dialog.showMessageBox(options))

async function offer(version: string, asked: boolean): Promise<void> {
  if (offering || (!asked && declined === version)) return
  offering = true
  try {
    const busy = (await refreshDeps.probe())?.busy?.length ?? 0
    // Not while something is working, unless the person is the one who asked.
    if (busy > 0 && !asked) {
      setTimeout(() => void offer(version, false), BUSY_RETRY_MS)
      return
    }
    const working = busy > 0 ? `\n\nSomething is working right now. Installing restarts this app, not the daemon: the work carries on, and the daemon is updated once nothing is working.` : ''
    const choice = await say({
      type: 'question',
      message: `omni ${version} is ready to install`,
      detail: `It was checked: it is signed by the same developer as this copy. omni will quit and open again. Your sessions are kept by the daemon and aren’t affected.${working}`,
      buttons: ['Install and Restart', 'Later'],
      defaultId: 1,
      cancelId: 1,
    })
    if (choice.response === 0) autoUpdater.quitAndInstall(false, true)
    else declined = version
  } finally {
    offering = false
  }
}

async function onDownloaded(info: UpdateDownloadedEvent): Promise<void> {
  const why = await verifyUpdate(info.downloadedFile, info.version, { run, unpack, bundle: bundle() })
  if (why) {
    ready = undefined
    refused = `omni ${info.version} was downloaded but not installed: ${why}.`
    console.error(refused)
    if (manual) await say({ type: 'error', message: 'An update was refused', detail: refused, buttons: ['OK'] })
    return
  }
  refused = undefined
  ready = { version: info.version }
  await offer(info.version, manual)
}

async function check(asked: boolean): Promise<void> {
  manual = asked
  if (off) {
    if (asked) await say({ type: 'info', message: 'Updates are off', detail: off, buttons: ['OK'] })
    return
  }
  if (ready) return offer(ready.version, asked)
  checkedAt = Date.now()
  try {
    const found = await autoUpdater.checkForUpdates()
    const newer = found?.isUpdateAvailable === true
    if (asked && !newer) await say({ type: 'info', message: 'omni is up to date', detail: `This is ${app.getVersion()}, the latest release.`, buttons: ['OK'] })
    if (asked && newer && !ready) {
      await say({ type: 'info', message: `Downloading omni ${found?.updateInfo.version}`, detail: 'You’ll be asked before it is installed.', buttons: ['OK'] })
    }
  } catch (error) {
    console.error(`update check failed: ${error instanceof Error ? error.message : String(error)}`)
    if (asked) await say({ type: 'warning', message: 'Couldn’t check for updates', detail: 'omni couldn’t reach the release page. Check the connection and try again.', buttons: ['OK'] })
  }
}

// checkForUpdates is the person asking, from the menu or from the window.
export const checkForUpdates = (): Promise<void> => check(true)

function addMenuItem(): void {
  const menu = Menu.getApplicationMenu()
  const first = menu?.items[0]?.submenu
  if (!menu || !first) return
  // After "About", before the rest.
  first.insert(1, new MenuItem({ label: 'Check for Updates…', click: () => void checkForUpdates() }))
  Menu.setApplicationMenu(menu)
}

export async function startUpdates(): Promise<void> {
  addMenuItem()
  if (!app.isPackaged) {
    off = 'This is omni running from source, which doesn’t update itself.'
    return
  }
  off = updatesOff(parseSignature((await run('/usr/bin/codesign', ['-dv', '--verbose=4', bundle()])).output))
  if (off) {
    console.warn(`updates are off: ${off}`)
    return
  }
  // The app's own releases, not the repository's "latest", which is the command line's.
  autoUpdater.setFeedURL({ provider: 'custom', updateProvider: AppReleasesProvider })
  autoUpdater.autoDownload = true
  autoUpdater.autoInstallOnAppQuit = false // quitting is not a yes
  autoUpdater.allowDowngrade = false
  autoUpdater.on('update-downloaded', (info) => void onDownloaded(info))
  autoUpdater.on('error', (error) => console.error(`updater: ${error.message}`))
  setTimeout(() => void check(false), FIRST_CHECK_MS)
  setInterval(() => {
    if (Date.now() - checkedAt >= EVERY_MS - 1000) void check(false)
  }, EVERY_MS / 6).unref()
}
