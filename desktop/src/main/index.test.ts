import { beforeEach, describe, expect, it, vi } from 'vitest'

// index.ts run against a stand-in Electron: what window it makes, what it registers, and
// whom each IPC handler answers. Nothing here starts Electron or a daemon.

type Handler = (e: { sender: unknown }, ...args: unknown[]) => unknown
type Listener = (...args: unknown[]) => void

const world = vi.hoisted(() => {
  const w = {
    packaged: false,
    handles: new Map<string, Handler>(),
    ons: new Map<string, Handler>(),
    windows: [] as { options: Record<string, unknown>; loaded: string[]; events: Map<string, Listener>; web: Record<string, unknown> & { events: Map<string, Listener>; openHandler?: () => unknown; url: string } }[],
    schemes: [] as unknown[],
    protocolHandlers: new Map<string, (r: { url: string }) => unknown>(),
    permissionRequest: undefined as undefined | ((...a: unknown[]) => void),
    permissionCheck: undefined as undefined | ((...a: unknown[]) => boolean),
    devicePermission: undefined as undefined | ((...a: unknown[]) => boolean),
    opened: [] as string[],
    openedPaths: [] as string[],
    clipboard: [] as unknown[],
    dialogs: [] as Record<string, unknown>[],
    dialogAnswer: 0,
    pressed: true,
    focused: true,
    ready: Promise.resolve(),
    menu: undefined as unknown,
  }
  return w
})

vi.mock('electron', () => {
  class BrowserWindow {
    static getAllWindows = () => world.windows
    webContents: Record<string, unknown> & { events: Map<string, Listener>; url: string }
    constructor(options: Record<string, unknown>) {
      const events = new Map<string, Listener>()
      const webEvents = new Map<string, Listener>()
      const web = {
        id: world.windows.length + 1,
        events: webEvents,
        url: '',
        on: (name: string, fn: Listener) => webEvents.set(name, fn),
        setWindowOpenHandler: (fn: () => unknown) => ((web as { openHandler?: () => unknown }).openHandler = fn),
        getURL: () => web.url,
        isDestroyed: () => false,
        send: () => {},
      }
      this.webContents = web
      const entry = { options, loaded: [] as string[], events, web }
      world.windows.push(entry as never)
      Object.assign(this, {
        once: (name: string, fn: Listener) => events.set(name, fn),
        on: (name: string, fn: Listener) => events.set(name, fn),
        loadURL: async (url: string) => {
          entry.loaded.push(url)
          web.url = url
        },
        isDestroyed: () => false,
        isFocused: () => world.focused,
        show: () => {},
        focus: () => {},
        close: () => {},
      })
    }
  }
  return {
    app: {
      get isPackaged() {
        return world.packaged
      },
      on: () => {},
      quit: () => {},
      exit: () => {},
      requestSingleInstanceLock: () => true,
      isReady: () => true,
      whenReady: () => world.ready,
      getPath: () => '/nowhere',
      dock: { setIcon: () => {} },
      moveToApplicationsFolder: () => false,
    },
    BrowserWindow,
    Menu: {
      buildFromTemplate: (t: unknown) => t,
      setApplicationMenu: (m: unknown) => void (world.menu = m),
    },
    ClipboardItem: class {
      constructor(public items: unknown) {}
    },
    clipboard: {
      writeText: async (t: string) => void world.clipboard.push(t),
      write: async (items: unknown[]) => void world.clipboard.push(...items),
    },
    dialog: {
      showMessageBox: async (_win: unknown, options: Record<string, unknown>) => {
        world.dialogs.push(options)
        return { response: world.dialogAnswer }
      },
    },
    ipcMain: {
      handle: (name: string, fn: Handler) => world.handles.set(name, fn),
      on: (name: string, fn: Handler) => world.ons.set(name, fn),
    },
    nativeTheme: { shouldUseDarkColors: false },
    protocol: {
      registerSchemesAsPrivileged: (s: unknown[]) => world.schemes.push(...s),
      handle: (scheme: string, fn: (r: { url: string }) => unknown) => world.protocolHandlers.set(scheme, fn),
    },
    session: {
      defaultSession: {
        setPermissionRequestHandler: (fn: (...a: unknown[]) => void) => (world.permissionRequest = fn),
        setPermissionCheckHandler: (fn: (...a: unknown[]) => boolean) => (world.permissionCheck = fn),
        setDevicePermissionHandler: (fn: (...a: unknown[]) => boolean) => (world.devicePermission = fn),
      },
    },
    shell: {
      openExternal: async (url: string) => void world.opened.push(url),
      openPath: async (p: string) => {
        world.openedPaths.push(p)
        return ''
      },
    },
  }
})
// A press is the daemon module's to see: here the test says whether there was one.
vi.mock('./daemon', () => ({ serveDaemon: () => {}, sessionWorkspace: async () => '/work', watchPresses: () => {}, usePress: () => world.pressed }))
vi.mock('./watch', () => ({ watchSessions: () => ({ running: () => false, waiting: () => false }) }))
vi.mock('./updater', () => ({ startUpdates: async () => {} }))
vi.mock('./sidecar', () => ({ launchedFrom: () => 'elsewhere' }))
vi.mock('./openDocument', async (real) => ({
  ...(await real<typeof import('./openDocument')>()),
  fileDeps: { realpath: async (p: string) => p, isFile: async () => true, identity: async (p: string) => p, quarantine: async () => '' },
}))

async function start({ packaged = false, devURL }: { packaged?: boolean; devURL?: string } = {}) {
  vi.resetModules()
  world.packaged = packaged
  world.handles.clear()
  world.ons.clear()
  world.windows.length = 0
  world.schemes.length = 0
  world.protocolHandlers.clear()
  world.opened.length = 0
  world.openedPaths.length = 0
  world.clipboard.length = 0
  world.pressed = true
  world.focused = true
  world.dialogs.length = 0
  world.dialogAnswer = 0
  if (devURL === undefined) delete process.env.ELECTRON_RENDERER_URL
  else process.env.ELECTRON_RENDERER_URL = devURL
  await import('./index')
  await new Promise((r) => setTimeout(r, 0))
  const win = world.windows[0]!
  const call = (name: string, sender: unknown, ...args: unknown[]) => world.handles.get(name)!({ sender }, ...args)
  return { win, page: win.web, call }
}

beforeEach(() => {
  delete process.env.ELECTRON_RENDERER_URL
})

describe('main process: the window', () => {
  it('makes one sandboxed, isolated window with the preload and no Node', async () => {
    const { win } = await start()
    expect(world.windows).toHaveLength(1)
    expect(win.options.webPreferences).toMatchObject({ contextIsolation: true, sandbox: true, nodeIntegration: false, webviewTag: false, webSecurity: true })
    expect(String((win.options.webPreferences as { preload: string }).preload)).toMatch(/preload\/index\.js$/)
  })

  it('loads the built page from app://omni, not file://', async () => {
    const { win } = await start({ packaged: true })
    expect(win.loaded).toEqual(['app://omni/index.html'])
    expect(world.schemes).toEqual([{ scheme: 'app', privileges: expect.objectContaining({ standard: true, secure: true }) }])
    const served = (await world.protocolHandlers.get('app')!({ url: 'app://omni/../../package.json' })) as Response
    expect(served.status).toBe(404)
    expect(served.headers.get('content-security-policy')).toContain("default-src 'none'")
  })

  it('ignores ELECTRON_RENDERER_URL in a packaged app', async () => {
    const { win } = await start({ packaged: true, devURL: 'https://evil.example/' })
    expect(win.loaded).toEqual(['app://omni/index.html'])
  })

  it('takes the dev server when run from source', async () => {
    const { win } = await start({ packaged: false, devURL: 'http://localhost:5173' })
    expect(win.loaded).toEqual(['http://localhost:5173'])
  })

  it('refuses every permission, and offers no device', async () => {
    await start()
    for (const permission of ['media', 'geolocation', 'notifications', 'clipboard-read', 'clipboard-sanitized-write', 'midi', 'pointerLock']) {
      const grant = vi.fn()
      world.permissionRequest!({}, permission, grant, { requestingUrl: 'app://omni/index.html', isMainFrame: true })
      expect(grant, permission).toHaveBeenCalledWith(false)
      expect(world.permissionCheck!({}, permission, 'app://omni/', {}), permission).toBe(false)
    }
    expect(world.devicePermission!({})).toBe(false)
  })

  it('stays on its page: navigation elsewhere, redirects, new windows and webviews are refused', async () => {
    const { page } = await start({ packaged: true })
    const navigate = (event: string, url: string) => {
      const e = { preventDefault: vi.fn() }
      page.events.get(event)!(e, url)
      return e.preventDefault.mock.calls.length > 0
    }
    expect(navigate('will-navigate', 'https://example.com/')).toBe(true)
    expect(navigate('will-navigate', 'file:///etc/passwd')).toBe(true)
    expect(navigate('will-navigate', 'app://omni/index.html#gallery')).toBe(false)
    expect(navigate('will-redirect', 'https://example.com/')).toBe(true)
    const attach = { preventDefault: vi.fn() }
    page.events.get('will-attach-webview')!(attach)
    expect(attach.preventDefault).toHaveBeenCalled()
    expect(page.openHandler!()).toEqual({ action: 'deny' })
  })
})

describe('main process: IPC answers only the window’s own page', () => {
  it('open-external opens an https link from the page, and nothing from elsewhere', async () => {
    const { page, call } = await start()
    await call('open-external', {}, 'https://example.com/')
    await call('open-external', page, 'http://example.com/')
    await call('open-external', page, 'file:///Applications/Calculator.app')
    expect(world.opened).toEqual([])
    await call('open-external', page, 'https://example.com/a')
    expect(world.opened).toEqual(['https://example.com/a'])
  })

  it('copies only for the page, and only text or a PNG', async () => {
    const { page, call } = await start()
    expect(await call('clipboard:write-text', {}, 'x')).toBe(false)
    expect(await call('clipboard:write-text', page, 'copied')).toBe(true)
    expect(await call('clipboard:write-image', page, new Uint8Array([1, 2, 3]))).toBe(false)
    expect(await call('clipboard:write-image', page, new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0]))).toBe(true)
    expect(world.clipboard).toHaveLength(2)
    expect(world.clipboard[0]).toBe('copied')
  })

  // A page that ran someone else's script could send what it shows out in a link, so
  // a link opens and a copy is made only just after a press in the focused window.
  it('opens a link or copies only just after a press, in the focused window', async () => {
    const { page, call } = await start()
    world.pressed = false
    await call('open-external', page, 'https://example.com/a')
    expect(await call('clipboard:write-text', page, 'copied')).toBe(false)
    world.pressed = true
    world.focused = false
    await call('open-external', page, 'https://example.com/a')
    expect(await call('clipboard:write-text', page, 'copied')).toBe(false)
    expect(world.opened).toEqual([])
    expect(world.clipboard).toEqual([])
  })

  it('open-document refuses another sender, and asks before a macro file', async () => {
    const { page, call } = await start()
    expect(await call('open-document', {}, 'ses_1', 'a.docx')).toBe('refused')
    expect(await call('open-document', page, 'ses_1', 'a.docx')).toBeUndefined()
    expect(world.openedPaths).toEqual(['/work/a.docx'])
    expect(world.dialogs).toHaveLength(0)
    world.dialogAnswer = 0
    expect(await call('open-document', page, 'ses_1', 'run‮me.xlsm')).toBe('It wasn’t opened.')
    expect(world.dialogs[0]).toMatchObject({ type: 'warning', defaultId: 0, cancelId: 0, buttons: ['Cancel', 'Open'] })
    expect(String(world.dialogs[0]!.message)).toContain('run[U+202E]me.xlsm')
    expect(world.openedPaths).toEqual(['/work/a.docx'])
    world.dialogAnswer = 1
    expect(await call('open-document', page, 'ses_1', 'run.xlsm')).toBeUndefined()
    expect(world.openedPaths).toEqual(['/work/a.docx', '/work/run.xlsm'])
  })

  it('disk-image calls refuse another sender', async () => {
    const { call } = await start()
    expect(await call('disk-image:where', {})).toBe('elsewhere')
    expect(await call('disk-image:move', {})).toBe('refused')
  })

  it('every handler it registers is one this test knows', async () => {
    await start()
    expect([...world.handles.keys()].sort()).toEqual(['clipboard:write-image', 'clipboard:write-text', 'disk-image:move', 'disk-image:where', 'open-document', 'open-external', 'take-open-settings'])
  })

  it('Settings… in the menu tells the window, and a window made for it asks', async () => {
    await start()
    const app = (world.menu as { submenu: { label?: string; click?: () => void }[] }[])[0]!
    const take = world.handles.get('take-open-settings')!
    const sender = world.windows[0]!.web
    expect(take({ sender })).toBe(false)
    app.submenu.find((i) => i.label === 'Settings…')!.click!()
    expect(take({ sender: {} })).toBe(false)
    expect(take({ sender })).toBe(true)
    expect(take({ sender })).toBe(false)
  })
})
