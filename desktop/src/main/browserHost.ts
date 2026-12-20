import { spawn } from 'node:child_process'
import { join } from 'node:path'
import { app, BrowserWindow, session } from 'electron'
import type { Session, WebContents } from 'electron'
import { HOST_SWITCH, hostRules } from './browserHostRules'
import type { Note } from './browserHostRules'

// omni's browser, as the app ships it: `omni Browser`, beside the app's own binary in
// Contents/MacOS and signed under its own identifier, runs this and nothing else of the app
// (entry.ts). Only the daemon's browser driver starts it, over a DevTools pipe, through the
// daemon's egress proxy, in the profile the daemon chose (Playwright passes
// --user-data-dir). Every page it loads is hostile, so it holds nothing worth taking: no
// daemon client, no preload, no window of the app, no updater, no Keychain (the app's
// cookie-encryption fuse is off, so Electron never asks for a key). What a page may do is
// the daemon's to decide; this only keeps Electron from doing more than Chrome would.
//
// It talks to the driver through one page of its own, the control page: an about:blank
// window that never navigates. A new tab is a window.open there (DevTools can't make a
// window in Electron), and the notes the driver needs are put on a list there for it to
// read over the same pipe. Nothing else crosses: there is no ipcMain handler, socket or file.

const rules = hostRules({ version: app.getVersion() })

const profile = app.commandLine.getSwitchValue('user-data-dir')
const egress = rules.egressReady(app.commandLine.getSwitchValue('proxy-server'), app.commandLine.getSwitchValue('proxy-bypass-list'))
if (!profile || !app.commandLine.hasSwitch(HOST_SWITCH.slice(2)) || !egress) {
  process.stderr.write("omni Browser: it runs only for omni's browser driver, which gives it a profile and the daemon's proxy\n")
  app.exit(2)
} else {
  // QUIC is UDP, which the proxy can't carry; set here as well as by the driver.
  app.commandLine.appendSwitch('disable-quic')
  // The file pickers a page could open, whatever the driver passed besides (the last
  // value of a switch is the one Chromium reads, so the driver's are kept in it).
  app.commandLine.appendSwitch('disable-blink-features', rules.blinkOff(app.commandLine.getSwitchValue('disable-blink-features')))
  app.commandLine.appendSwitch('disable-features', rules.featuresOff(app.commandLine.getSwitchValue('disable-features')))
  // Everything Electron would write goes under the driver's profile, which the daemon
  // empties before each launch, never under the app's own folder.
  app.setPath('userData', profile)
  app.setPath('sessionData', profile)
  app.setPath('crashDumps', `${profile}/crashDumps`)
  app.setPath('logs', `${profile}/logs`)
}

// Every renderer sandboxed, whatever a window asks for. No Dock icon, no menu: it is a part
// of omni, not an app a person uses.
app.enableSandbox()
app.setActivationPolicy?.('prohibited')

let control: BrowserWindow | undefined
// The tabs the host opened for the driver, by web contents, numbered in the order the
// driver asked for them, so a note can name one without Electron's own ids.
const tabs = new Map<number, number>()
let lastTab = 0

// Never quit for want of windows: the driver closes the browser by closing the pipe.
app.on('window-all-closed', () => {})

// The host is a program in the app's bundle, so LaunchServices knows it by the app's
// identifier: while it runs, opening omni from the Finder, the Dock or Spotlight comes
// here (as a reopen, a file or an address) instead of starting the app. Each is passed
// on by starting the app's own program (rules.relaunch); the app keeps to one instance
// itself. Nothing from the request goes with it, and a page can send none of these.
let relayed = 0
function relay(): void {
  const to = rules.relaunch(process.execPath)
  if (!to || Date.now() - relayed < 2000) return
  relayed = Date.now()
  try {
    spawn(to.command, to.args, { detached: true, stdio: 'ignore', env: { PATH: '/usr/bin:/bin' } }).unref()
  } catch {
    // Nothing more the host can do: the person opens omni again.
  }
}
app.on('activate', relay)
app.on('open-file', (e) => {
  e.preventDefault()
  relay()
})
app.on('open-url', (e) => {
  e.preventDefault()
  relay()
})
app.on('web-contents-created', (_e, wc) => guard(wc))

// The proxy's challenge is answered by the driver over DevTools, as for Chrome. Nothing here
// answers one, and Electron cancels an unhandled login.
app.on('certificate-error', (e, _wc, _url, _err, _cert, callback) => {
  e.preventDefault()
  callback(false)
})
app.on('select-client-certificate', (e, _wc, _url, _list, callback) => {
  // No certificate: the person's own are never offered to a page.
  e.preventDefault()
  ;(callback as () => void)()
})

function guard(wc: WebContents): void {
  // UDP can't go through the egress proxy, so WebRTC gets none.
  wc.setWebRTCIPHandlingPolicy(rules.webrtcPolicy)
  wc.setAudioMuted(true)
  wc.on('will-attach-webview', (e) => e.preventDefault())
  wc.on('will-frame-navigate', (e) => {
    if (!rules.mayNavigate(e.url, e.isMainFrame, isControl(wc))) e.preventDefault()
  })
  wc.on('will-redirect', (e) => {
    if (!rules.mayNavigate(e.url, e.isMainFrame, isControl(wc))) e.preventDefault()
  })
  // Electron gives the first device when nobody chooses; nobody is offered one.
  wc.on('select-bluetooth-device', (e, _list, callback) => {
    e.preventDefault()
    callback('')
  })
  wc.setWindowOpenHandler((d) => {
    if (rules.mayOpen(isControl(wc), d.url, d.features)) return { action: 'allow', overrideBrowserWindowOptions: { ...rules.window, webPreferences: rules.webPreferences } }
    tell({ url: d.url, opener: tabs.get(wc.id) ?? 0, post: Boolean(d.postBody) })
    return { action: 'deny' }
  })
  wc.on('did-create-window', (win) => {
    if (!isControl(wc)) return
    lastTab += 1
    tabs.set(win.webContents.id, lastTab)
    const id = win.webContents.id
    win.on('closed', () => tabs.delete(id))
    tell({ tab: lastTab })
  })
}

function isControl(wc: WebContents): boolean {
  return control !== undefined && !control.isDestroyed() && control.webContents.id === wc.id
}

function tell(n: Note): void {
  if (!control || control.isDestroyed()) return
  control.webContents.executeJavaScript(rules.push(n), false).catch(() => {})
}

function lockDown(s: Session): void {
  // Electron grants what a page asks for unless told otherwise. Camera, microphone,
  // location, notifications, MIDI, clipboard, screen capture, HID, USB, serial: none.
  s.setPermissionRequestHandler((_wc, _permission, callback) => callback(false))
  s.setPermissionCheckHandler(() => false)
  s.setDevicePermissionHandler(() => false)
  s.setDisplayMediaRequestHandler((_req, callback) => callback({}))
  s.setSpellCheckerEnabled(false)
  // Every document is sandboxed without modals, so nothing on a page can print (SANDBOX).
  // A Signed HTTP Exchange, of any type, is refused (FEATURES_OFF).
  s.webRequest.onHeadersReceived((d, callback) => callback(rules.refused(d.responseHeaders) ? { cancel: true } : { responseHeaders: rules.headers(d.resourceType, d.responseHeaders) }))
  // A download goes where the driver's DevTools download rules put it. If they haven't
  // claimed one, Electron would ask the person where to save it: instead it lands in the
  // profile, which the daemon empties, under a name the page didn't choose.
  let downloads = 0
  s.on('will-download', (_e, item) => {
    if (item.getSavePath() === '') item.setSavePath(join(profile, 'downloads', `download-${++downloads}`))
  })
  s.on('select-hid-device', (e, _d, callback) => {
    e.preventDefault()
    callback()
  })
  s.on('select-serial-port', (e, _ports, _wc, callback) => {
    e.preventDefault()
    callback('')
  })
  s.on('select-usb-device', (e, _d, callback) => {
    e.preventDefault()
    callback()
  })
}

void app.whenReady().then(() => {
  lockDown(session.defaultSession)
  control = new BrowserWindow({ ...rules.window, title: rules.controlTitle, webPreferences: rules.webPreferences })
  // Without the control page the driver can't open a tab, so the browser goes with it.
  control.on('closed', () => app.quit())
  // The title carries the host's version, which the driver checks against the daemon's.
  control.webContents.once('did-finish-load', () => {
    control?.webContents.executeJavaScript(`document.title = ${JSON.stringify(rules.controlTitle)}; 0`, false).catch(() => {})
  })
  void control.loadURL('about:blank')
})
