import { spawn } from 'node:child_process'
import { basename, join } from 'node:path'
import { app, BrowserWindow, clipboard, ClipboardItem, dialog, ipcMain, nativeTheme, protocol, session, shell, type WebContents, Menu } from 'electron'
import { PAGE_URL, PRIVILEGES, rendererRoot, SCHEME, serveAsset } from './appProtocol'
import { CLOSE_NOTE, explain, markNoteSeen, noteSeen } from './closeNote'
import { menuTemplate } from './menu'
import { type QuitNote, explainQuit, quitNoteSilenced, silenceQuitNote } from './quitNote'
import { serveDaemon, sessionWorkspace, usePress, watchPresses } from './daemon'
import { IMAGE_HOW } from './diskImage'
import { fileDeps, MACRO_NOTE, openDocument } from './openDocument'
import { backstop, NOTE_GRACE_MS, quitWatchdog } from './quitWatchdog'
import { launchedFrom } from './sidecar'
import { startUpdates } from './updater'
import { watchSessions } from './watch'
import { clipboardPng, clipboardText, externalURL, permits, rendererURL, staysOnPage, windowOptions } from './window'

const devURL = rendererURL(process.env.ELECTRON_RENDERER_URL, app.isPackaged)

// Before ready, as Electron requires: the scheme the built page is served from.
protocol.registerSchemesAsPrivileged([{ scheme: SCHEME, privileges: PRIVILEGES }])

// One app at a time. LaunchServices usually sees to that, but while omni Browser runs it
// holds the app's bundle identifier, and it passes an open of omni on as `open -n`
// (browserHost.ts): a second instance then only brings the first one's window forward.
const first = app.requestSingleInstanceLock()
if (!first) app.exit(0)
app.on('second-instance', () => {
  if (!app.isReady()) return
  const win = mainWindow && !mainWindow.isDestroyed() ? mainWindow : createWindow()
  if (win.isMinimized()) win.restore()
  win.show()
  win.focus()
})

let mainWindow: BrowserWindow | undefined
let sessionsRunning: () => boolean = () => false
let asksWaiting: () => boolean = () => false
let quitting = false
// A quit while a session works says, once and plainly, that omni carries on. The note is a
// dialog the person answers; the daemon is never asked and never waited on, and the quit
// goes ahead whatever happens to it.
let quitExplained = false
// Once a quit is really going ahead, the process leaves within seconds even if a window or
// helper stalls it (a quit was seen to hang on a blank window). A note waiting for a person has a longer limit.
const watchdog = quitWatchdog(() => app.exit(0), {
  set: (leave, ms) => {
    const timer = setTimeout(leave, ms)
    const stop = backstop(spawn, process.pid, process.execPath, ms / 1000 + 5)
    return () => {
      clearTimeout(timer)
      stop()
    }
  },
})
app.on('before-quit', (e) => {
  quitting = true
  if (quitExplained) {
    watchdog.arm()
    return
  }
  quitExplained = true
  let running = false
  let waiting = false
  try {
    waiting = asksWaiting()
    running = waiting || sessionsRunning()
  } catch {
    // The quit isn't held up by a watcher that failed.
  }
  if (!running) {
    watchdog.arm()
    return
  }
  // Electron turns a SIGTERM into this same quit, so a note can be up with no person to
  // answer it. It is left a while for a person to read, then the quit goes ahead.
  watchdog.arm(NOTE_GRACE_MS)
  e.preventDefault()
  const state = app.getPath('userData')
  const parent = mainWindow && !mainWindow.isDestroyed() && mainWindow.isVisible() ? mainWindow : undefined
  const options = (note: QuitNote) => ({
    type: 'info' as const,
    message: note.message,
    detail: note.detail,
    buttons: [note.quit, note.cancel],
    defaultId: 0,
    cancelId: 1,
    checkboxLabel: 'checkbox' in note ? note.checkbox : undefined,
  })
  void explainQuit({
    running: () => true,
    waiting: () => waiting,
    silenced: () => quitNoteSilenced(state),
    silence: () => silenceQuitNote(state),
    show: async (note) => {
      const said = parent ? await dialog.showMessageBox(parent, options(note)) : await dialog.showMessageBox(options(note))
      return { quit: said.response === 0, ticked: said.checkboxChecked }
    },
  }).then((go) => {
    if (go) return app.quit()
    // The person stayed: nothing is left counting down, and the next quit asks again.
    watchdog.disarm()
    quitting = false
    quitExplained = false
  })
})

function createWindow(): BrowserWindow {
  const win = new BrowserWindow(windowOptions(join(__dirname, '../preload/index.js'), nativeTheme.shouldUseDarkColors, app.isPackaged))
  mainWindow = win
  watchPresses(win.webContents)
  win.once('ready-to-show', () => win.show())
  // The first close with sessions running explains itself once, then closes.
  let explained = false
  win.on('close', (e) => {
    if (explained) return
    const state = app.getPath('userData')
    const deps = {
      running: sessionsRunning,
      seen: () => noteSeen(state),
      markSeen: () => markNoteSeen(state),
      quitting: () => quitting,
      show: async () => {
        await dialog.showMessageBox(win, { type: 'info', message: CLOSE_NOTE.message, detail: CLOSE_NOTE.detail, buttons: [CLOSE_NOTE.button] })
      },
    }
    if (quitting || !deps.running() || deps.seen()) return
    e.preventDefault()
    explained = true
    void explain(deps).then(() => {
      if (!win.isDestroyed()) win.close()
    })
  })
  win.on('closed', () => {
    if (mainWindow === win) mainWindow = undefined
  })

  // The app is one page. Anything that tries to go elsewhere goes through openExternal.
  win.webContents.on('will-navigate', (e, url) => {
    if (!staysOnPage(win.webContents.getURL(), url)) e.preventDefault()
  })
  win.webContents.on('will-redirect', (e, url) => {
    if (!staysOnPage(win.webContents.getURL(), url)) e.preventDefault()
  })
  win.webContents.on('will-attach-webview', (e) => e.preventDefault())
  win.webContents.setWindowOpenHandler(() => ({ action: 'deny' }))

  void win.loadURL(devURL ?? PAGE_URL)
  return win
}

void app.whenReady().then(() => {
  // A second instance is on its way out (app.exit above): it starts nothing, the daemon
  // and the updater least of all.
  if (!first) return
  // A packaged app takes its icon from the bundle. Run from source, the Dock would show
  // Electron's, so point it at the same image.
  if (!app.isPackaged && process.platform === 'darwin') {
    app.dock?.setIcon(join(__dirname, '../../packaging/icon.png'))
  }
  // The page's files, each answered with the content policy (appProtocol.ts).
  const root = rendererRoot(__dirname)
  protocol.handle(SCHEME, (request) => serveAsset(root, request.url))

  // Electron grants a page's permission requests unless told otherwise. This page needs
  // none (window.ts), so all are refused, and no device is offered.
  const ses = session.defaultSession
  ses.setPermissionRequestHandler((_web, permission, grant, details) => grant(permits(permission, details.requestingUrl)))
  ses.setPermissionCheckHandler((_web, permission, origin) => permits(permission, origin))
  ses.setDevicePermissionHandler(() => false)

  serveDaemon(() => mainWindow?.webContents)
  const watched = watchSessions(() => mainWindow, createWindow)
  sessionsRunning = watched.running
  asksWaiting = watched.waiting

  // A page that ran someone else's script could send what it shows out in a link's
  // address, or fill the clipboard, so both happen only from the focused window, just
  // after the person pressed something in it: one press, one of them, and nothing else
  // on that press (usePress).
  const onPress = (sender: WebContents, within?: number) => sender === mainWindow?.webContents && mainWindow.isFocused() && usePress(sender, within)

  // Only the window's own page may open a link, and only an https one.
  ipcMain.handle('open-external', (e, url: unknown) => {
    if (!onPress(e.sender)) return
    const href = externalURL(url)
    if (href) void shell.openExternal(href)
  })

  // Copy, from the window's own page: text or a PNG, written and never read back.
  ipcMain.handle('clipboard:write-text', async (e, text: unknown) => {
    const ok = onPress(e.sender) ? clipboardText(text) : undefined
    if (ok === undefined) return false
    await clipboard.writeText(ok)
    return true
  })
  ipcMain.handle('clipboard:write-image', async (e, png: unknown) => {
    const ok = onPress(e.sender, 15_000) ? clipboardPng(png) : undefined
    if (!ok) return false
    await clipboard.write([new ClipboardItem({ 'image/png': new Blob([ok as BlobPart], { type: 'image/png' }) })])
    return true
  })

  ipcMain.handle('disk-image:where', (e) => (e.sender === mainWindow?.webContents ? launchedFrom() : 'elsewhere'))
  // Moving is the app's own: it copies itself to Applications, opens that copy, and
  // ejects the image. It only goes ahead from a copy that is on one.
  ipcMain.handle('disk-image:move', (e): string | undefined => {
    if (e.sender !== mainWindow?.webContents) return 'refused'
    if (launchedFrom() !== 'disk-image') return undefined
    try {
      // Never replaces a copy that's already there: that one may be newer, or running.
      let exists = false
      const moved = app.moveToApplicationsFolder({
        conflictHandler: () => {
          exists = true
          return false
        },
      })
      if (exists) return 'There’s already an omni in Applications, so nothing was replaced. Eject the disk image and open that one.'
      return moved ? undefined : 'It wasn’t moved.'
    } catch (error) {
      return `${error instanceof Error ? error.message : 'It couldn’t be moved.'} ${IMAGE_HOW}`
    }
  })

  // Opening a file hands it to another app, so it too waits for a press, as a link does.
  ipcMain.handle('open-document', (e, sessionId: unknown, path: unknown) => {
    if (e.sender !== mainWindow?.webContents) return 'refused'
    if (!onPress(e.sender)) return 'Click Open to open it.'
    const win = mainWindow
    // A macro-enabled file an agent wrote has no download mark, so Office opens it without
    // Protected View. It opens only once the person says so.
    const confirmMacros = async (file: string) => {
      if (!win || win.isDestroyed()) return false
      const { response } = await dialog.showMessageBox(win, {
        type: 'warning',
        message: MACRO_NOTE.message(basename(file)),
        detail: MACRO_NOTE.detail,
        buttons: [MACRO_NOTE.cancel, MACRO_NOTE.open],
        defaultId: 0,
        cancelId: 0,
      })
      return response === 1
    }
    return openDocument({ ...fileDeps, workspace: sessionWorkspace, open: (p) => shell.openPath(p), confirmMacros }, sessionId, path)
  })

  // A window made just now hasn't listened yet, so it is told by asking.
  let settingsWanted = false
  ipcMain.handle('take-open-settings', (e) => {
    if (e.sender !== mainWindow?.webContents) return false
    const wanted = settingsWanted
    settingsWanted = false
    return wanted
  })
  Menu.setApplicationMenu(
    Menu.buildFromTemplate(
      menuTemplate(app.name, () => {
        settingsWanted = true
        const win = mainWindow ?? createWindow()
        win.show()
        win.focus()
        win.webContents.send('open-settings')
      }),
    ),
  )

  createWindow()
  void startUpdates()
  app.on('activate', () => {
    if (BrowserWindow.getAllWindows().length === 0) createWindow()
  })
})

// Sessions belong to the daemon, so quitting here stops nothing.
app.on('window-all-closed', () => {
  if (process.platform !== 'darwin') app.quit()
})
