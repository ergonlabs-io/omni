import { EventEmitter } from 'node:events'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { RENOUNCE } from './approve'

// The renderer's daemon connections, with a stand-in Electron and socket: each page has
// one at a time, and it is closed when the page goes.

type Handler = (e: { sender: unknown }, ...args: unknown[]) => unknown

const world = vi.hoisted(() => ({
  handles: new Map<string, Handler>(),
  ons: new Map<string, Handler>(),
  transports: [] as { closed: boolean; sent: string[]; close(): void; send(f: string): void; onClose?: () => void; onFrame?: (f: string) => void }[],
  hold: undefined as undefined | Promise<void>,
  shown: [] as string[],
  log: '/nowhere/daemon.log',
  installs: 0,
  approved: 0,
  pressed: [] as boolean[],
  setup: undefined as undefined | { on: boolean; chrome?: string },
}))

// The person's own answer, in the daemon's dialog, is approve.ts's to get: here it only
// counts how many times it would have been asked.
vi.mock('./approve', async (original) => ({
  ...(await original<typeof import('./approve')>()),
  approve: async (_deps: unknown, _input: unknown, pressed = false) => {
    world.approved++
    world.pressed.push(pressed)
    return { ok: true }
  },
}))

vi.mock('electron', () => ({
  app: { getVersion: () => '0' },
  BrowserWindow: { fromWebContents: () => undefined },
  dialog: {},
  shell: { showItemInFolder: (path: string) => world.shown.push(path) },
  ipcMain: {
    handle: (name: string, fn: Handler) => world.handles.set(name, fn),
    on: (name: string, fn: Handler) => world.ons.set(name, fn),
  },
}))
vi.mock('@ergonlabs/omni-client/node', () => ({
  connectSocket: async () => {
    await world.hold
    const t = {
      closed: false,
      sent: [] as string[],
      onClose: undefined as undefined | (() => void),
      close() {
        if (t.closed) return
        t.closed = true
        t.onClose?.()
      },
      send(f: string) {
        t.sent.push(f)
      },
    }
    world.transports.push(t)
    return t
  },
}))
vi.mock('./sidecar', () => ({
  checkDaemon: async () => ({ state: 'answering' }), daemonSocket: () => '/nowhere.sock', daemonLog: () => world.log, cliPath: () => undefined,
  browserSetup: async () => world.setup,
  installChrome: async (onLine: (line: string) => void) => {
    world.installs++
    onLine('Downloading Chrome for Testing.')
    return { ok: true, output: 'Installed.' }
  },
}))
vi.mock('./keepCurrent', () => ({ settled: async () => {} }))

class Page extends EventEmitter {
  static next = 1
  id = Page.next++
  destroyed = false
  received: unknown[][] = []
  isDestroyed = () => this.destroyed
  send = (...args: unknown[]) => this.received.push(args)
  destroy() {
    this.destroyed = true
    this.emit('destroyed')
  }
}

let page: Page
const connect = (sender: unknown = page) => world.handles.get('daemon:connect')!({ sender }) as Promise<number>

beforeEach(async () => {
  vi.resetModules()
  world.handles.clear()
  world.ons.clear()
  world.transports.length = 0
  world.hold = undefined
  world.shown.length = 0
  world.log = '/nowhere/daemon.log'
  world.installs = 0
  world.approved = 0
  world.pressed.length = 0
  world.setup = undefined
  page = new Page()
  const { serveDaemon } = await import('./daemon')
  serveDaemon(() => page as never)
})

describe('Chrome install IPC', () => {
  it('only installs for the app’s own page and streams the command’s output there', async () => {
    const install = world.handles.get('chrome:install')!
    expect(world.installs).toBe(0)
    expect(() => install({ sender: new Page() })).toThrow('refused')
    expect(world.installs).toBe(0)
    expect(await install({ sender: page }, 'ignored renderer command')).toEqual({ ok: true, output: 'Installed.' })
    expect(world.installs).toBe(1)
    expect(page.received).toEqual([['chrome:output', 'Downloading Chrome for Testing.']])
  })

  it('does not send output to a destroyed page', async () => {
    page.destroy()
    await world.handles.get('chrome:install')!({ sender: page })
    expect(page.received).toEqual([])
  })
})

// On a Mac, when the daemon answers and says real websites have no browser to run in,
// the app's page is offered Chrome for Testing, and only a press from that page
// downloads it.
describe('Chrome for Testing offered', () => {
  it.runIf(process.platform === 'darwin')('offers once, downloads on the page’s press only, and tells only the app’s page', async () => {
    world.setup = { on: true, chrome: 'missing' }
    const check = world.handles.get('daemon:check')!
    await expect(async () => check({ sender: new Page() })).rejects.toThrow('refused')
    await check({ sender: page })
    await vi.waitFor(() => expect(page.received.at(-1)).toEqual(['chrome:ready', { state: 'offer', want: 'missing' }]))
    await check({ sender: page })
    await new Promise((done) => setTimeout(done, 10)) // sleep: let a second ensure run, if one would
    expect(world.installs).toBe(0)
    expect(() => world.handles.get('chrome:download')!({ sender: new Page() })).toThrow('refused')
    expect(world.installs).toBe(0)
    await world.handles.get('chrome:download')!({ sender: page })
    await vi.waitFor(() => expect(page.received.at(-1)).toEqual(['chrome:ready', { state: 'ready' }]))
    expect(world.installs).toBe(1)
    expect(await world.handles.get('chrome:ready')!({ sender: page })).toEqual({ state: 'ready' })
    expect(() => world.handles.get('chrome:ready')!({ sender: new Page() })).toThrow('refused')
  })

  it('offers nothing when the browser is off', async () => {
    world.setup = { on: false }
    await world.handles.get('daemon:check')!({ sender: page })
    await new Promise((done) => setTimeout(done, 10)) // sleep: let an offer come, if one would
    expect(page.received.filter(([name]) => name === 'chrome:ready')).toEqual([])
    expect(world.installs).toBe(0)
  })
})

describe('daemon connections', () => {
  it('refuses a page that isn’t the window’s', async () => {
    await expect(connect(new Page())).rejects.toThrow('refused')
    expect(world.transports).toHaveLength(0)
  })

  it('closes a page’s connection when the page goes', async () => {
    await connect()
    expect(world.transports[0]!.closed).toBe(false)
    page.destroy()
    expect(world.transports[0]!.closed).toBe(true)
  })

  it('keeps one connection a page, closing the one before', async () => {
    const first = await connect()
    const second = await connect()
    expect(second).not.toBe(first)
    expect(world.transports.map((t) => t.closed)).toEqual([true, false])
    page.destroy()
    expect(world.transports.map((t) => t.closed)).toEqual([true, true])
    expect(page.listenerCount('destroyed')).toBe(0)
  })

  it('watches a page once, however often it connects', async () => {
    await connect()
    await connect()
    await connect()
    expect(page.listenerCount('destroyed')).toBe(1)
  })

  it('closes a connection that opens after its page went', async () => {
    let open: () => void = () => {}
    world.hold = new Promise((r) => (open = r))
    const pending = connect()
    page.destroy()
    open()
    await expect(pending).rejects.toThrow()
    expect(world.transports[0]!.closed).toBe(true)
  })

  it('leaves no connection behind when two connects cross', async () => {
    let open: () => void = () => {}
    world.hold = new Promise((r) => (open = r))
    const a = connect()
    const b = connect()
    open()
    await Promise.all([a, b])
    expect(world.transports.filter((t) => !t.closed)).toHaveLength(1)
  })

  it('sends a frame only on the page’s current connection', async () => {
    const id = await connect()
    const send = world.ons.get('daemon:send')!
    send({ sender: page }, id, '{"jsonrpc":"2.0","id":1,"method":"daemon.status","params":{}}')
    send({ sender: page }, id + 1, '{"jsonrpc":"2.0","id":2,"method":"daemon.status","params":{}}')
    send({ sender: new Page() }, id, '{"jsonrpc":"2.0","id":3,"method":"daemon.status","params":{}}')
    expect(world.transports[0]!.sent).toEqual([RENOUNCE, '{"jsonrpc":"2.0","id":1,"method":"daemon.status","params":{}}'])
  })

  // A call the window doesn't make isn't passed on, and is answered so nothing hangs.
  it('passes on only the calls the window makes', async () => {
    const id = await connect()
    const send = world.ons.get('daemon:send')!
    send({ sender: page }, id, '{"jsonrpc":"2.0","id":7,"method":"session.grantNetwork","params":{}}')
    send({ sender: page }, id, '{"jsonrpc":"2.0","id":8,"method":"gateway.setKey","params":{"name":"g","key":"k"}}')
    expect(world.transports[0]!.sent).toEqual([RENOUNCE])
    expect(page.received.filter(([c]) => c === 'daemon:frame').map(([, , f]) => JSON.parse(f as string).id)).toEqual([7, 8])
  })

  // The daemon won't ask the person for a connection that said this first, so a page
  // can't put up omni's dialog however it spells its frames.
  it('renounces a person’s yes on a page’s connection before anything of the page’s', async () => {
    const id = await connect()
    expect(world.transports[0]!.sent).toEqual([RENOUNCE])
    world.ons.get('daemon:send')!({ sender: page }, id, '{"jsonrpc":"2.0","id":1,"method":"daemon.hello","params":{}}')
    expect(world.transports[0]!.sent[0]).toBe(RENOUNCE)
  })

  it('passes on no frame of a page’s that asks for a person’s yes', async () => {
    const id = await connect()
    const send = world.ons.get('daemon:send')!
    for (const frame of [
      '{"jsonrpc":"2.0","id":1,"method":"approval.confirm"}',
      '{"jsonrpc":"2.0","id":2,"method":"approval.authenticate"}',
      '{"jsonrpc":"2.0","id":3,"method":"approval.c\\u006fnfirm"}',
      '{"jsonrpc":"2.0","id":4,"METHOD":"approval.confirm"}',
      '[{"jsonrpc":"2.0","id":5,"method":"approval.confirm"}]',
      '{"jsonrpc":"2.0","id":6,"method":"approval.challenge"}',
    ])
      send({ sender: page }, id, frame)
    expect(world.transports[0]!.sent).toEqual([RENOUNCE])
    expect(page.received.filter(([name]) => name === 'daemon:frame')).toHaveLength(5)
  })
})

describe('approvals:decide', () => {
  // Only the app's own page may ask, and only for itself: another page gets nothing, and
  // no connection is opened or person asked for it.
  const input = { sessionId: 'ses_1', approvalId: 'apr_1', decision: 'allow_once', clientMsgId: 'm1' }
  it('is only for the app’s own page', async () => {
    const decide = world.handles.get('approvals:decide')!
    expect(await decide({ sender: new Page() }, input)).toEqual({ ok: false, problem: 'refused' })
    expect(world.transports).toHaveLength(0)
  })

  // A page's script can make events of its own, but not the system's: without a press
  // just now, it can't have omni's dialog put up.
  const showApproval = (id = 'apr_1') =>
    world.transports[0]!.onFrame!(`{"jsonrpc":"2.0","method":"session.event","params":{"item":{"kind":"approval_request","body":{"approvalId":"${id}"}}}}`)

  it('asks only just after the person pressed something', async () => {
    await connect()
    showApproval()
    world.transports.length = 0
    const decide = world.handles.get('approvals:decide')!
    expect(await decide({ sender: page }, input)).toEqual({ ok: false, problem: 'Press Allow to say yes.' })
    page.emit('input-event', {}, { type: 'mouseMove' })
    expect(await decide({ sender: page }, input)).toEqual({ ok: false, problem: 'Press Allow to say yes.' })
    expect(world.transports).toHaveLength(0)
    // A release, or the character a key makes, isn't a press.
    for (const type of ['mouseUp', 'keyUp', 'char']) page.emit('input-event', {}, { type })
    expect(await decide({ sender: page }, input)).toEqual({ ok: false, problem: 'Press Allow to say yes.' })
    expect(world.approved).toBe(0)
    // One click, down and up, asks once; a second ask needs another press.
    page.emit('input-event', {}, { type: 'mouseDown' })
    page.emit('input-event', {}, { type: 'mouseUp' })
    expect(await decide({ sender: page }, input)).toEqual({ ok: true })
    expect(await decide({ sender: page }, input)).toEqual({ ok: false, problem: 'Press Allow to say yes.' })
    expect(world.approved).toBe(1)
    // A letter typed into the message box is no yes; Return is.
    page.emit('input-event', {}, { type: 'rawKeyDown', key: 'a' })
    expect(await decide({ sender: page }, input)).toEqual({ ok: false, problem: 'Press Allow to say yes.' })
    page.emit('input-event', {}, { type: 'rawKeyDown', key: 'Enter' })
    expect(await decide({ sender: page }, input)).toEqual({ ok: true })
    expect(world.approved).toBe(2)
    // A key held down repeats, but a repeat isn't another press.
    page.emit('input-event', {}, { type: 'rawKeyDown', key: 'Enter', modifiers: ['isAutoRepeat'] })
    page.emit('input-event', {}, { type: 'keyDown', key: ' ', modifiers: ['isautorepeat'] })
    page.emit('input-event', {}, { type: 'keyDown', key: ' ', isAutoRepeat: true })
    expect(await decide({ sender: page }, input)).toEqual({ ok: false, problem: 'Press Allow to say yes.' })
    page.emit('input-event', {}, { type: 'keyDown', key: ' ', modifiers: [] })
    expect(await decide({ sender: page }, input)).toEqual({ ok: true })
    expect(world.approved).toBe(3)
    const { recentlyTouched } = await import('./daemon')
    page.emit('input-event', {}, { type: 'mouseDown' })
    expect(recentlyTouched(page as never, Date.now() + 5000)).toBe(false)
  })

  // One press is one thing: a link opened, a copy, or a yes, whichever asks first. A
  // page's script can't ride the click the person made to say yes to open a link too,
  // nor take a yes with the one they made to copy.
  it('serves a press to one thing only', async () => {
    await connect()
    showApproval()
    world.transports.length = 0
    const decide = world.handles.get('approvals:decide')!
    const { usePress } = await import('./daemon')
    page.emit('input-event', {}, { type: 'mouseDown' })
    expect(usePress(page as never)).toBe(true)
    expect(usePress(page as never)).toBe(false)
    expect(usePress(page as never, 15_000)).toBe(false)
    expect(await decide({ sender: page }, input)).toEqual({ ok: false, problem: 'Press Allow to say yes.' })
    page.emit('input-event', {}, { type: 'mouseDown' })
    expect(await decide({ sender: page }, input)).toEqual({ ok: true })
    expect(usePress(page as never)).toBe(false)
    expect(world.approved).toBe(1)
    // A letter typed is a press, but not one that opens or copies; Return is.
    page.emit('input-event', {}, { type: 'rawKeyDown', key: 'a' })
    expect(usePress(page as never)).toBe(false)
    page.emit('input-event', {}, { type: 'rawKeyDown', key: 'Enter' })
    expect(usePress(page as never)).toBe(true)
  })

  // On the page's own connection too: a script there can say no, but not yes.
  it('passes a yes on the page’s connection only after a press', async () => {
    const id = await connect()
    showApproval()
    const send = world.ons.get('daemon:send')!
    const yes = '{"jsonrpc":"2.0","id":5,"method":"approval.decide","params":{"approvalId":"apr_1","decision":"allow_once","clientMsgId":"m"}}'
    const no = '{"jsonrpc":"2.0","id":6,"method":"approval.decide","params":{"approvalId":"apr_1","decision":"reject_once","clientMsgId":"m"}}'
    send({ sender: page }, id, yes)
    expect(world.transports[0]!.sent).toEqual([RENOUNCE])
    expect(page.received.filter(([c]) => c === 'daemon:frame').map(([, , f]) => JSON.parse(f as string)).at(-1)).toMatchObject({ id: 5, error: { message: 'Press Allow to say yes.' } })
    send({ sender: page }, id, no)
    expect(world.transports[0]!.sent).toEqual([RENOUNCE, no])
    page.emit('input-event', {}, { type: 'mouseDown' })
    send({ sender: page }, id, yes)
    expect(world.transports[0]!.sent).toEqual([RENOUNCE, no, yes])
    send({ sender: page }, id, yes)
    expect(world.transports[0]!.sent).toHaveLength(3)
  })

  // The page says which approval a press is for. With the signed app the press is the
  // whole yes for a browser step, so it counts only for one the page was sent before it.
  it('takes a press only for an approval the page was shown before it', async () => {
    await connect()
    const decide = world.handles.get('approvals:decide')!
    page.emit('input-event', {}, { type: 'mouseDown' })
    expect(await decide({ sender: page }, input)).toEqual({ ok: false, problem: 'Press Allow to say yes.' })
    page.emit('input-event', {}, { type: 'mouseDown' })
    showApproval()
    expect(await decide({ sender: page }, input)).toEqual({ ok: false, problem: 'Press Allow to say yes.' })
    expect(world.approved).toBe(0)
    page.emit('input-event', {}, { type: 'mouseDown' })
    showApproval('apr_2')
    expect(await decide({ sender: page }, input)).toEqual({ ok: true })
    expect(await decide({ sender: page }, { ...input, approvalId: 'apr_2' })).toEqual({ ok: false, problem: 'Press Allow to say yes.' })
    page.emit('input-event', {}, { type: 'mouseDown' })
    expect(await decide({ sender: page }, { ...input, approvalId: 'apr_2' })).toEqual({ ok: true })
    expect(await decide({ sender: new Page() }, input)).toEqual({ ok: false, problem: 'refused' })
    expect(world.approved).toBe(2)
    // Pointing at nothing, neither press was on a button: the daemon asks in its dialog.
    expect(world.pressed).toEqual([false, false])
  })

  // With one press as the whole yes, the press is the yes to the button it was on: the
  // one the page said the pointer was over before the click, fixed as the system
  // delivered it, and there, with its approval, for a moment first.
  it('binds a click to the Allow button it was on, and to nothing else', async () => {
    vi.useFakeTimers({ toFake: ['Date'] })
    try {
      const later = (ms = 1000) => vi.setSystemTime(Date.now() + ms)
      await connect()
      const decide = world.handles.get('approvals:decide')!
      const point = world.ons.get('approvals:point')!
      showApproval('apr_1')
      showApproval('apr_2')
      const click = () => page.emit('input-event', {}, { type: 'mouseDown' })
      const pressedFor = async (over: object) => {
        world.pressed.length = 0
        await decide({ sender: page }, { ...input, ...over })
        return world.pressed[0]
      }

      point({ sender: page }, 'apr_1', 'allow_once')
      later()
      click()
      expect(await pressedFor({})).toBe(true)

      // Another approval, or a wider answer, than the button pressed.
      click()
      expect(await pressedFor({ approvalId: 'apr_2' })).toBe(false)
      click()
      expect(await pressedFor({ decision: 'allow_always' })).toBe(false)

      // Pointing after the click moves nothing.
      point({ sender: page }, null)
      later()
      click()
      point({ sender: page }, 'apr_1', 'allow_once')
      expect(await pressedFor({})).toBe(false)

      // A button that came under the pointer just now, as a card scrolled in.
      point({ sender: page }, 'apr_2', 'allow_once')
      later(100)
      click()
      expect(await pressedFor({ approvalId: 'apr_2' })).toBe(false)
      // Nor one whose approval was sent just now.
      later()
      showApproval('apr_3')
      point({ sender: page }, 'apr_3', 'allow_once')
      vi.setSystemTime(Date.now() + 100)
      click()
      expect(await pressedFor({ approvalId: 'apr_3' })).toBe(false)

      // A key is on nothing: it gets the dialog.
      point({ sender: page }, 'apr_1', 'allow_once')
      later()
      page.emit('input-event', {}, { type: 'rawKeyDown', key: 'Enter' })
      expect(await pressedFor({})).toBe(false)

      // Only an approval the page was sent, only an Allow, and only from the app's page.
      point({ sender: page }, 'apr_9', 'allow_once')
      later()
      click()
      expect(await pressedFor({ approvalId: 'apr_9' })).toBeUndefined()
      point({ sender: page }, 'apr_1', 'reject_once')
      later()
      click()
      expect(await pressedFor({ decision: 'reject_once' })).toBe(false)
      point({ sender: page }, null)
      point({ sender: new Page() }, 'apr_1', 'allow_once')
      later()
      click()
      expect(await pressedFor({})).toBe(false)

      // A new page points at nothing.
      point({ sender: page }, 'apr_1', 'allow_once')
      later()
      page.emit('did-start-navigation')
      click()
      expect(await pressedFor({})).toBe(false)
    } finally {
      vi.useRealTimers()
    }
  })
})

describe('Show log', () => {
  const show = (sender: unknown = page) => world.handles.get('daemon:show-log')!({ sender })

  it('shows the daemon’s log in the Finder, and takes no path from the page', () => {
    world.log = __filename
    expect(world.handles.get('daemon:show-log')!({ sender: page }, '/etc/passwd')).toBeUndefined()
    expect(world.shown).toEqual([__filename])
  })

  it('says where it would be when there is none', () => {
    expect(show()).toContain('/nowhere/daemon.log')
    expect(world.shown).toEqual([])
  })

  it('is only for the app’s own page', () => {
    expect(() => show(new Page())).toThrow('refused')
  })
})
