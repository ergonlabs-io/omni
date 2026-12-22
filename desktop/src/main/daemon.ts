import { existsSync } from 'node:fs'
import { app, BrowserWindow, dialog, ipcMain, shell, type WebContents } from 'electron'
import { connectSocket } from '@ergonlabs/omni-client/node'
import { OmniClient, type Transport } from '@ergonlabs/omni-client'
import { approve, RENOUNCE } from './approve'
import { type Ask, confirmGateway, confirmLoosening } from './confirmCall'
import { unlock } from './documentPassword'
import { field, refusalFor, screen, write } from './frames'
import { addKey, setGatewayKey } from './keyAdd'
import { daemonStatus, restartNow, settled } from './keepCurrent'
import { browserSetup, checkDaemon, cliPath, daemonLog, daemonSocket, installChrome } from './sidecar'
import { chromeKeeper } from './chromeReady'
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
const touched = new WeakMap<WebContents, { at: number; order: number; activates: boolean; on?: Pointed }>()
const GESTURE_MS = 3000
// order counts what this process saw, presses and approvals alike, so which came
// first is known even within one millisecond.
let order = 0
// One press is one event: the press, not its release, and for a key the down event
// Chromium sends (rawKeyDown, or keyDown where it sends that instead; never both).
// A key held down repeats its down event, but is still one press: a repeat isn't one.
const GESTURES = new Set(['mouseDown', 'rawKeyDown', 'keyDown'])

// repeated says whether an input event is a held key's repeat. Electron names it in
// the event's modifiers, spelled isAutoRepeat at run time and in lower case in its
// types, so either is taken, as is a flag of that name.
const repeated = (input: { modifiers?: string[]; isAutoRepeat?: boolean }) =>
  input.isAutoRepeat === true || (input.modifiers ?? []).some((m) => m.toLowerCase() === 'isautorepeat')

export const recentlyTouched = (web: WebContents, now = Date.now()) => now - (touched.get(web)?.at ?? -Infinity) <= GESTURE_MS

// activates says a press is one that works a button or a link: a click, Return or the
// space bar. Typing a letter in the message box is a press too, but not one that means
// open this or copy that.
const activates = (input: { type: string; key?: string }) => input.type === 'mouseDown' || input.key === 'Enter' || input.key === ' '

// watchPresses starts counting a page's presses. The window does it as it opens, so a
// press made before the page first connects counts too. Once a page.
const pressWatched = new WeakSet<WebContents>()
export function watchPresses(web: WebContents): void {
  if (pressWatched.has(web)) return
  pressWatched.add(web)
  web.on('input-event', (_e, input) => {
    if (!GESTURES.has(input.type) || repeated(input)) return
    // A click is on what the pointer was over: fixed now, as the system delivers the
    // press, so nothing the page says after it moves it. A key is on nothing: Return or
    // the space bar typed anywhere would be on whatever the page last said had the focus,
    // so a key press gets omni's dialog as well.
    const on = input.type === 'mouseDown' ? pointed.get(web) : undefined
    touched.set(web, { at: Date.now(), order: ++order, activates: activates(input), on })
  })
  // A new page starts pointing at nothing.
  web.on('did-start-navigation', () => pointed.delete(web))
}

// Pointed is an approval's Allow button the page says the pointer is over, with its
// answer, and the order and time at which it said so.
//
// For a browser step the signed app's press is the person's whole yes (approve.ts), so
// it has to be the yes to the button the person pressed and nothing else. Which button
// that was only the page knows, so it says, as the pointer moves, and a
// press is bound to what it said before the press, here, when the system delivers it.
// A click elsewhere in the window, on the message box or another card, is bound to
// nothing, and a page that says something else after the press moves nothing. What
// this can't do is stop a page that a site took over from pointing at an approval it
// was sent, while the person clicks something else: a page draws what it likes. So it
// counts only for an approval the page was sent (noteShown), and a press is one yes.
//
// Both have to have held for a moment before the press (DWELL): a card that scrolls or
// is put in under a pointer at rest just as the person clicks is pointed at honestly,
// but it isn't what they meant to press, so that press gets the dialog.
type Pointed = { approvalId: string; decision: string; order: number; ms: number }
const pointed = new WeakMap<WebContents, Pointed>()
const DWELL = 600

const OPTION = /^allow_[a-z_]{1,40}$/

// point notes where the page says the pointer is: on an approval's Allow button, or
// (with no approval) on none.
export const point = (web: WebContents, approvalId: unknown, decision: unknown) => {
  const ok = typeof approvalId === 'string' && typeof decision === 'string' && OPTION.test(decision) && shown.get(web)?.has(approvalId)
  if (ok) pointed.set(web, { approvalId, decision, order: ++order, ms: Date.now() })
  else pointed.delete(web)
}

// boundTo says whether a press was on this approval's button, with this answer, pointed
// at before the press, and that button and its approval there for DWELL before it.
const boundTo = (web: WebContents, press: { order: number; at: number; on?: Pointed }, input: unknown) => {
  const on = press.on
  if (!on || !input || typeof input !== 'object') return false
  const { approvalId, decision } = input as { approvalId?: unknown; decision?: unknown }
  const sent = shown.get(web)?.get(on.approvalId)
  return (
    on.approvalId === approvalId &&
    on.decision === decision &&
    on.order < press.order &&
    press.at - on.ms >= DWELL &&
    sent !== undefined &&
    press.at - sent.ms >= DWELL
  )
}

// spent is the order of the press each page last used up. One press is one thing the
// page may do only on a press: opening a link, a copy, an image copy, a dialog of this
// process's or a yes, whichever asks first. Counted apart, a page's script could
// open a link with the press the person made to copy, or to say yes.
const spent = new WeakMap<WebContents, number>()

// usePress takes the person's last press for one thing a page may do only on a press,
// such as opening a link or copying, if it was a click, Return or space and nothing
// has used it yet.
// within is how long after the press it may come: an image to copy is drawn first.
export const usePress = (web: WebContents, within = GESTURE_MS, now = Date.now()): boolean => {
  const press = touched.get(web)
  if (!press || !press.activates || now - press.at > within || spent.get(web) === press.order) return false
  spent.set(web, press.order)
  return true
}

// spendTouch takes the person's last press for one request, and says its order: a
// press asks for one yes, so a page can't turn one click into a run of dialogs, and
// one already used for something else asks for none. Only a click, Return or space
// is one: a letter typed into the message box is no yes, or a page could take each
// keystroke for one. Which button was pressed is the page's to say, so it isn't
// checked here beyond pressedFor.
export const spendTouch = (web: WebContents, now = Date.now()): number | undefined => spendPress(web, now)?.order

// spendPress is spendTouch, with what the press was bound to.
const spendPress = (web: WebContents, now = Date.now()) => {
  if (!recentlyTouched(web, now)) return undefined
  const press = touched.get(web)
  touched.delete(web)
  if (!press || !press.activates || spent.get(web) === press.order) return undefined
  spent.set(web, press.order)
  return press
}

// shown is the order in which each approval first reached a page, read from the daemon's own frames
// as this process passes them on. For a browser step the signed app's press is the
// person's whole yes (approve.ts), with no dialog of omni's after it, so a press counts
// only for an approval the page had already been sent when the person pressed: one
// that turns up after the click can't take it.
const shown = new WeakMap<WebContents, Map<string, { order: number; ms: number }>>()
const SHOWN_MAX = 2000
const APPROVAL_ID = /"approvalId":"([A-Za-z0-9_.:-]{1,200})"/g

export const noteShown = (web: WebContents, frame: string) => {
  if (!frame.includes('"approvalId"')) return
  let ids = shown.get(web)
  if (!ids) shown.set(web, (ids = new Map()))
  for (const [, id] of frame.matchAll(APPROVAL_ID)) {
    if (ids.has(id!)) continue
    // The oldest go first: an approval waits minutes, not thousands of steps.
    if (ids.size >= SHOWN_MAX) ids.delete(ids.keys().next().value!)
    ids.set(id!, { order: ++order, ms: Date.now() })
  }
}

// pressedFor says whether the press spendTouch took came after the page was sent this
// approval.
export const pressedFor = (web: WebContents, approvalId: unknown, at: number) => {
  const seen = typeof approvalId === 'string' ? shown.get(web)?.get(approvalId) : undefined
  return seen !== undefined && at > seen.order
}

// askIn puts up a dialog of this process's own over the page's window, Cancel first.
const askIn =
  (web: WebContents): Ask =>
  async (message, detail, yes) => {
    const win = BrowserWindow.fromWebContents(web)
    if (!win || win.isDestroyed()) return false
    const { response } = await dialog.showMessageBox(win, { type: 'warning', message, detail, buttons: ['Cancel', yes], defaultId: 0, cancelId: 0 })
    return response === 1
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

  // omni's browser made ready: once the daemon answers, and only when it says real
  // websites have no browser to run in, the page offers Chrome for Testing, and a
  // person's Download starts it.
  const chrome = chromeKeeper({
    platform: process.platform,
    setup: browserSetup,
    install: installChrome,
    publish: (state) => {
      const web = trusted()
      if (web && !web.isDestroyed()) web.send('chrome:ready', state)
    },
  })
  ipcMain.handle('chrome:ready', (e) => {
    if (!fromApp(e.sender)) throw new Error('refused')
    return chrome.state()
  })
  ipcMain.handle('chrome:download', (e) => {
    if (!fromApp(e.sender)) throw new Error('refused')
    void chrome.download()
  })

  ipcMain.handle('daemon:check', async (e, retry: unknown) => {
    if (!fromApp(e.sender)) throw new Error('refused')
    const check = await checkDaemon(retry === true)
    if (check.state === 'answering') {
      await settled()
      void chrome.ensure()
    }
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
    watchPresses(web)
    if (!watched.has(webId)) {
      watched.add(webId)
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
      noteShown(web, frame)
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
    const web = e.sender
    const answer = (reply: string) => {
      if (!web.isDestroyed() && connections.get(web.id)?.id === id) web.send('daemon:frame', id, reply)
    }
    // Only the calls the window makes, read as the daemon reads them (frames.ts). A key,
    // a password and a person's yes each have a call of this process's own instead.
    const s = screen(frame)
    if ('pass' in s) return c.transport.send(s.pass)
    if ('refuse' in s) {
      if (s.refuse !== null) answer(refusalFor(s.refuse, s.message))
      return
    }
    // A yes to an approval goes on only just after a press, and for an approval the
    // page was sent before it, as through approvals:decide: a page's script can't
    // answer a session's question for the person.
    if (s.ask === 'press') {
      const at = spendTouch(web)
      const approvalId = field(s.call.params, 'approvalId')
      if (at === undefined || !pressedFor(web, approvalId, at)) {
        if (s.call.id !== undefined) answer(refusalFor(s.call.id, 'Press Allow to say yes.'))
        return
      }
      return c.transport.send(write(s.call))
    }
    // The ones that give more than they show are asked about here too, after a press:
    // one press, one dialog (confirmCall.ts).
    const deps = { connect: () => connectSocket(daemonSocket()), version: app.getVersion(), ask: askIn(web) }
    const outcome =
      s.ask === 'gateway'
        ? confirmGateway(deps, s.call, () => spendTouch(web) !== undefined)
        : confirmLoosening(deps, s.call, spendTouch(web) !== undefined)
    void outcome.then((o) => {
      if ('reply' in o) answer(o.reply)
      else if ('send' in o && connections.get(web.id)?.id === id) c.transport.send(o.send)
    })
  })

  // gateways:setKey is the one way a gateway's key leaves the renderer, as keys:add is
  // for a provider's.
  ipcMain.handle('gateways:setKey', (e, input: unknown) => {
    if (!fromApp(e.sender)) return { ok: false, problem: 'refused' }
    return setGatewayKey(() => connectSocket(daemonSocket()), input, app.getVersion())
  })

  // keys:add is the one way a provider key leaves the renderer. This process opens its
  // own connection for it, sends key.add, and answers with what came back, never the key.
  ipcMain.handle('keys:add', (e, input: unknown) => {
    if (!fromApp(e.sender)) return { ok: false, problem: 'refused' }
    return addKey(() => connectSocket(daemonSocket()), input, app.getVersion())
  })

  // approvals:decide is the one way the window asks for a yes only a person may give,
  // just after the person pressed something, and for an approval the window was shown
  // before that press. This process asks the daemon, which takes the press as the yes
  // for a browser step from the signed app, and otherwise asks the person in a dialog
  // of its own (approve.ts).
  ipcMain.handle('approvals:decide', (e, input: unknown) => {
    if (!fromApp(e.sender)) return { ok: false, problem: 'refused' }
    const press = spendPress(e.sender)
    const approvalId = input && typeof input === 'object' ? (input as { approvalId?: unknown }).approvalId : undefined
    if (press === undefined || !pressedFor(e.sender, approvalId, press.order)) return { ok: false, problem: 'Press Allow to say yes.' }
    // The press is said to the daemon only when it was a click on this approval's button,
    // with this answer, as pointed before the press; otherwise the daemon asks in its dialog.
    return approve({ connect: () => connectSocket(daemonSocket()), version: app.getVersion() }, input, boundTo(e.sender, press, input))
  })

  // approvals:point is the page saying where the pointer is, for the next click to be
  // bound to (point). It answers nothing.
  ipcMain.on('approvals:point', (e, approvalId: unknown, decision: unknown) => {
    if (fromApp(e.sender)) point(e.sender, approvalId, decision)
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
