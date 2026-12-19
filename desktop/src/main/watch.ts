import { join } from 'node:path'
import { app, type BrowserWindow, ipcMain, Notification, powerMonitor, powerSaveBlocker } from 'electron'
import { followRoster, OmniClient, type Roster } from '@ergonlabs/omni-client'
import { connectSocket } from '@ergonlabs/omni-client/node'
import { alerts, alertText, anyRunning, badgeCount, pendingApprovals, showsBanner, type Alert } from './notifications'
import { cleanPrefs, type Prefs, wantsAwake } from './prefs'
import { loadPrefs, savePrefs } from './prefsFile'
import { reconnecting } from './reconnect'
import { checkDaemon, daemonSocket } from './sidecar'

const RETRY_MS = 2000
const AWAKE_LINGER_MS = 30_000 // a turn ending and the next starting shouldn't let go

// watchSessions keeps its own connection, because notifications have to work with
// the window closed, when there's no renderer to hear anything (§6 of docs/design.md).
// It returns whether any session has a turn open, for what the window's close says.
export function watchSessions(window: () => BrowserWindow | undefined, createWindow: () => BrowserWindow): { running(): boolean; waiting(): boolean } {
  let openSession: string | undefined // what the window is showing
  let waiting: string | undefined // what a click asked for, until the window takes it
  let before: Roster | undefined
  const showing = new Set<Notification>() // one that's collected can't be clicked
  const prefsFile = join(app.getPath('userData'), 'prefs.json')
  let prefs = loadPrefs(prefsFile)
  let blocker: number | undefined
  let letGo: ReturnType<typeof setTimeout> | undefined

  const keepAwake = () => {
    const want = before !== undefined && wantsAwake(anyRunning(before), prefs, powerMonitor.onBatteryPower)
    if (want) {
      clearTimeout(letGo)
      letGo = undefined
      blocker ??= powerSaveBlocker.start('prevent-app-suspension')
    } else if (blocker !== undefined && letGo === undefined) {
      letGo = setTimeout(() => {
        letGo = undefined
        if (blocker !== undefined) powerSaveBlocker.stop(blocker)
        blocker = undefined
      }, AWAKE_LINGER_MS)
    }
  }
  powerMonitor.on('on-battery', keepAwake)
  powerMonitor.on('on-ac', keepAwake)

  ipcMain.handle('prefs-get', (e): Prefs | undefined => (e.sender === window()?.webContents ? prefs : undefined))
  ipcMain.handle('prefs-set', (e, next: unknown): Prefs | undefined => {
    if (e.sender !== window()?.webContents) return undefined
    prefs = cleanPrefs(next)
    savePrefs(prefsFile, prefs)
    keepAwake()
    if (before) app.setBadgeCount(badgeCount(before, prefs))
    return prefs
  })

  ipcMain.on('session-open', (e, id: unknown) => {
    if (e.sender !== window()?.webContents) return
    openSession = typeof id === 'string' ? id : undefined
    if (openSession === waiting) waiting = undefined
  })
  ipcMain.handle('take-open-session', (e) => {
    if (e.sender !== window()?.webContents) return undefined
    const id = waiting
    waiting = undefined
    return id
  })

  const openAt = (id: string) => {
    waiting = id
    const win = window() ?? createWindow()
    win.show()
    win.focus()
    win.webContents.send('open-session', id)
  }

  const raise = (alert: Alert, roster: Roster) => {
    const win = window()
    if (win?.isFocused() && openSession === alert.sessionId) return
    if (alert.kind === 'approval' && prefs.bounce && prefs.approvals !== 'off') app.dock?.bounce('informational')
    if (!showsBanner(alert, prefs) || !Notification.isSupported()) return
    const n = new Notification({ title: 'omni', body: alertText(alert, roster.sessions.get(alert.sessionId)), silent: !prefs.sound })
    showing.add(n)
    n.on('click', () => {
      showing.delete(n)
      openAt(alert.sessionId)
    })
    n.on('close', () => showing.delete(n))
    n.show()
  }

  const onRoster = (roster: Roster) => {
    for (const alert of alerts(before, roster)) raise(alert, roster)
    before = roster
    app.setBadgeCount(badgeCount(roster, prefs))
    keepAwake()
  }

  // One loop: a close and a failed follow can't each start another. A client whose follow
  // failed is closed, so it isn't left open beside the next.
  reconnecting(
    async (lost) => {
      // With the window closed, this is what brings a stopped daemon back.
      await checkDaemon()
      const client = await OmniClient.connect(await connectSocket(daemonSocket()), {
        client: { name: 'omni-desktop-notifications', version: app.getVersion() },
      })
      client.onClose(lost)
      try {
        await followRoster(client, onRoster)
      } catch (error) {
        client.close()
        throw error
      }
    },
    (again) => setTimeout(again, RETRY_MS),
  )
  return { running: () => before !== undefined && anyRunning(before), waiting: () => before !== undefined && pendingApprovals(before) > 0 }
}
