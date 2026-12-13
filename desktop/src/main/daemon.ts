import { existsSync } from 'node:fs'
import { app, dialog, ipcMain, shell, type WebContents } from 'electron'
import { connectSocket } from '@ergonlabs/omni-client/node'
import { OmniClient, type Transport } from '@ergonlabs/omni-client'
import { approve, personFrame, personRefusal, RENOUNCE } from './approve'
import { unlock, passwordFrame, passwordRefusal } from './documentPassword'
import { addKey, keyFrame, refusal } from './keyAdd'
import { daemonStatus, restartNow, settled } from './keepCurrent'
import { checkDaemon, cliPath, daemonLog, daemonSocket, installChrome } from './sidecar'
import { checkForUpdates } from './updater'

// This process holds the daemon's socket, and the renderer sends frames through it.
// Each connection has an id, so a late frame from an old one can't reach a new one. A
// page has one at a time, and it is closed when the page goes.
const connections = new Map<number, { id: number; transport: Transport }>()
const watched = new Set<number>() // pages whose going closes their connection
let nextId = 1

// touched is when the person last clicked or typed in a page, as the system delivered it:
// a script in the page can make events of its own, but not these. A yes only a person
// may give is asked for only just after one, so a page can't put up omni's dialog at
// will (approvals:decide).
const touched = new WeakMap<WebContents, number>()
const GESTURE_MS = 3000
// One press is one event: the press, not its release, and for a key the down event
// Chromium sends (rawKeyDown, or keyDown where it sends that instead; never both).
// A key held down repeats its down event, but is still one press: a repeat isn't one.
const GESTURES = new Set(['mouseDown', 'rawKeyDown', 'keyDown'])

// repeated says whether an input event is a held key's repeat. Electron names it in
// the event's modifiers, spelled isAutoRepeat at run time and in lower case in its
// types, so either is taken, as is a flag of that name.
const repeated = (input: { modifiers?: string[]; isAutoRepeat?: boolean }) =>
  input.isAutoRepeat === true || (input.modifiers ?? []).some((m) => m.toLowerCase() === 'isautorepeat')

export const recentlyTouched = (web: WebContents, now = Date.now()) => now - (touched.get(web) ?? -Infinity) <= GESTURE_MS

// spendTouch takes the person's last press for one request: a press asks for one yes,
// so a page can't turn one click into a run of dialogs. Which button was pressed is
// the page's to say, so it isn't checked here; the dialog shows what is asked.
export const spendTouch = (web: WebContents, now = Date.now()) => {
  if (!recentlyTouched(web, now)) return false
  touched.delete(web)
  return true
}

const drop = (webId: number) => {
  const c = connections.get(webId)
  connections.delete(webId)
  c?.transport.close()
}

export function serveDaemon(trusted: () => WebContents | undefined): void {
  const fromApp = (sender: WebContents) => sender === trusted()

  ipcMain.handle('chrome:install', (e) => {
    if (!fromApp(e.sender)) throw new Error('refused')
    return installChrome((line) => {
      if (!e.sender.isDestroyed()) e.sender.send('chrome:output', line)
    })
  })

  ipcMain.handle('daemon:check', async (e, retry: unknown) => {
    if (!fromApp(e.sender)) throw new Error('refused')
    const check = await checkDaemon(retry === true)
    if (check.state === 'answering') await settled()
    return check
  })

  // The two copies of omni, the app's and the daemon's, for the window to show.
  ipcMain.handle('daemon:status', (e) => {
    if (!fromApp(e.sender)) throw new Error('refused')
    return daemonStatus()
  })

  // The person pressed Restart. It follows omni's rule: never a newer daemon, and never
  // while it would cut something off.
  ipcMain.handle('daemon:restart', (e) => {
    if (!fromApp(e.sender)) throw new Error('refused')
    return restartNow()
  })

  // Where this app's own omni is, for a command shown to be run in Terminal.
  ipcMain.handle('cli:path', (e) => {
    if (!fromApp(e.sender)) throw new Error('refused')
    return cliPath()
  })

  ipcMain.handle('app:check-updates', (e) => {
    if (!fromApp(e.sender)) throw new Error('refused')
    void checkForUpdates()
  })

  // The path is this process's own: the page names nothing, and nothing is run.
  ipcMain.handle('daemon:show-log', (e): string | undefined => {
    if (!fromApp(e.sender)) throw new Error('refused')
    const log = daemonLog()
    if (!existsSync(log)) return `There’s no log yet. It would be at ${log}.`
    shell.showItemInFolder(log)
    return undefined
  })

  ipcMain.handle('daemon:connect', async (e) => {
    if (!fromApp(e.sender)) throw new Error('refused')
    const web = e.sender
    const webId = web.id
    if (!watched.has(webId)) {
      watched.add(webId)
      web.on('input-event', (_e, input) => {
        if (GESTURES.has(input.type) && !repeated(input)) touched.set(web, Date.now())
      })
      web.once('destroyed', () => {
        watched.delete(webId)
        drop(webId)
      })
    }
    drop(webId)
    const transport = await connectSocket(daemonSocket())
    // Before anything of the page's: this connection can't have the person asked (approve.ts).
    transport.send(RENOUNCE)
    // The page may have gone, or asked again, while this one opened.
    if (web.isDestroyed()) {
      transport.close()
      throw new Error('the window closed')
    }
    drop(webId)
    const id = nextId++
    connections.set(webId, { id, transport })
    transport.onFrame = (frame) => {
      if (!web.isDestroyed()) web.send('daemon:frame', id, frame)
    }
    transport.onClose = () => {
      if (connections.get(webId)?.id === id) connections.delete(webId)
      if (!web.isDestroyed()) web.send('daemon:closed', id)
    }
    return id
  })

  ipcMain.on('daemon:send', (e, id: unknown, frame: unknown) => {
    const c = connections.get(e.sender.id)
    if (!c || !fromApp(e.sender) || c.id !== id || typeof frame !== 'string') return
    // A key travels only in keys:add, so this connection never carries one.
    const refused = keyFrame(frame)
    if (refused !== false) {
      if (refused !== null && !e.sender.isDestroyed()) e.sender.send('daemon:frame', id, refusal(refused))
      return
    }
    // Nor does a person's yes: one goes in approvals:decide.
    const person = personFrame(frame)
    if (person !== false) {
      if (person !== null && !e.sender.isDestroyed()) e.sender.send('daemon:frame', id, personRefusal(person))
      return
    }
    // Nor does a PDF's password: it goes in documents:unlock.
    const held = passwordFrame(frame)
    if (held === false) c.transport.send(frame)
    else if (held !== null && !e.sender.isDestroyed()) e.sender.send('daemon:frame', id, passwordRefusal(held))
  })

  // keys:add is the one way a provider key leaves the renderer. This process opens its
  // own connection for it, sends key.add, and answers with what came back, never the key.
  ipcMain.handle('keys:add', (e, input: unknown) => {
    if (!fromApp(e.sender)) return { ok: false, problem: 'refused' }
    return addKey(() => connectSocket(daemonSocket()), input, app.getVersion())
  })

  // approvals:decide is the one way the window asks for a yes only a person may give,
  // just after the person pressed something. This process asks the daemon, which asks
  // the person in a dialog of its own (approve.ts).
  ipcMain.handle('approvals:decide', (e, input: unknown) => {
    if (!fromApp(e.sender)) return { ok: false, problem: 'refused' }
    if (!spendTouch(e.sender)) return { ok: false, problem: 'Press Allow to say yes.' }
    return approve({ connect: () => connectSocket(daemonSocket()), version: app.getVersion() }, input)
  })

  // documents:unlock is the one way a PDF's password leaves the renderer, the same way.
  ipcMain.handle('documents:unlock', (e, input: unknown) => {
    if (!fromApp(e.sender)) return { ok: false, problem: 'refused' }
    return unlock(() => connectSocket(daemonSocket()), input, app.getVersion())
  })

  ipcMain.on('daemon:close', (e, id: unknown) => {
    const c = connections.get(e.sender.id)
    if (c && fromApp(e.sender) && c.id === id) c.transport.close()
  })

  ipcMain.handle('pick-folder', async (e) => {
    if (!fromApp(e.sender)) return undefined
    const picked = await dialog.showOpenDialog({ properties: ['openDirectory', 'createDirectory'] })
    return picked.canceled ? undefined : picked.filePaths[0]
  })
}

// sessionWorkspace asks the daemon, on a connection of this process's own, where a
// session works: its read-write folder. The renderer's word is never taken for it.
export async function sessionWorkspace(sessionId: string): Promise<string | undefined> {
  const client = await OmniClient.connect(await connectSocket(daemonSocket()), {
    client: { name: 'omni-desktop-open', version: app.getVersion() },
  })
  try {
    const { session } = await client.call('session.get', { sessionId })
    return (session.folders ?? []).find((f) => f.access === 'rw')?.path
  } finally {
    client.close()
  }
}
