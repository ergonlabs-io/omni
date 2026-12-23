import { contextBridge, ipcRenderer } from 'electron'

// The renderer's whole reach. Keep it narrow: agent text is rendered on the other
// side of this bridge.
contextBridge.exposeInMainWorld('omni', {
  // Run from a checkout rather than a packaged app (FROM_SOURCE in main/window.ts).
  fromSource: process.argv.includes('--omni-from-source'),
  chrome: {
    available: process.platform === 'darwin',
    install: (): Promise<unknown> => ipcRenderer.invoke('chrome:install'),
    onOutput: (listener: (line: string) => void) => {
      const receive = (_e: Electron.IpcRendererEvent, line: string) => listener(line)
      ipcRenderer.on('chrome:output', receive)
      return () => ipcRenderer.removeListener('chrome:output', receive)
    },
    // omni's browser made ready: watched, and downloaded only on a person's press
    // when the app offers it.
    ready: (): Promise<unknown> => ipcRenderer.invoke('chrome:ready'),
    onReady: (listener: (state: unknown) => void) => {
      const receive = (_e: Electron.IpcRendererEvent, state: unknown) => listener(state)
      ipcRenderer.on('chrome:ready', receive)
      return () => ipcRenderer.removeListener('chrome:ready', receive)
    },
    download: (): Promise<unknown> => ipcRenderer.invoke('chrome:download'),
  },
  openExternal: (url: string) => ipcRenderer.invoke('open-external', url),
  // Opens a file a session's turn changed in the person's own app for it. The main
  // process asks the daemon where the session works, and opens nothing outside it.
  openDocument: (sessionId: string, path: string): Promise<string | undefined> => ipcRenderer.invoke('open-document', sessionId, path),
  // Copy writes through the main process, so the page needs no clipboard permission.
  clipboard: {
    writeText: (text: string): Promise<boolean> => ipcRenderer.invoke('clipboard:write-text', text),
    writeImage: (png: Uint8Array): Promise<boolean> => ipcRenderer.invoke('clipboard:write-image', png),
  },
  pickFolder: (): Promise<string | undefined> => ipcRenderer.invoke('pick-folder'),
  // This app's own omni, for a command the window shows to run in Terminal.
  cliPath: (): Promise<string | undefined> => ipcRenderer.invoke('cli:path'),
  setOpenSession: (id: string | undefined) => ipcRenderer.send('session-open', id),
  onOpenSession: (listener: (id: string) => void) => {
    ipcRenderer.removeAllListeners('open-session')
    ipcRenderer.on('open-session', (_e, id: string) => listener(id))
  },
  takeOpenSession: (): Promise<string | undefined> => ipcRenderer.invoke('take-open-session'),
  // The app menu's Settings…, here or as this window opens.
  onOpenSettings: (listener: () => void) => {
    ipcRenderer.removeAllListeners('open-settings')
    ipcRenderer.on('open-settings', () => listener())
  },
  takeOpenSettings: (): Promise<boolean> => ipcRenderer.invoke('take-open-settings'),
  prefs: {
    get: (): Promise<unknown> => ipcRenderer.invoke('prefs-get'),
    set: (next: unknown): Promise<unknown> => ipcRenderer.invoke('prefs-set', next),
  },
  // A provider key goes to the main process, which sends it to key.add. Nothing comes
  // back with it.
  keys: {
    add: (input: unknown): Promise<unknown> => ipcRenderer.invoke('keys:add', input),
  },
  // A gateway's key goes the same way, to gateway.setKey.
  gateways: {
    setKey: (input: unknown): Promise<unknown> => ipcRenderer.invoke('gateways:setKey', input),
  },
  // A yes only a person may give goes to the main process, which asks the daemon to ask
  // the person in a system dialog of its own. Nothing comes back but whether it went.
  // Only macOS has that dialog, and run from source the app's own copy of omni may not
  // be the daemon's, so elsewhere it isn't offered and the card shows the command.
  approvals: process.argv.includes('--omni-from-source') || process.platform !== 'darwin'
    ? undefined
    : {
        decide: (input: unknown): Promise<unknown> => ipcRenderer.invoke('approvals:decide', input),
        // Where the pointer is: on an approval's Allow button, or on none. The main
        // process binds the next click to it, so a click is the yes to the button
        // pressed. It answers nothing.
        point: (approvalId: string | null, decision?: string): void => ipcRenderer.send('approvals:point', approvalId, decision),
      },
  // A PDF's password goes to the main process, which sends it to document.password.
  // Nothing comes back with it.
  documents: {
    unlock: (input: unknown): Promise<unknown> => ipcRenderer.invoke('documents:unlock', input),
  },
  // Where this copy of omni was opened from, and a way out of a disk image.
  diskImage: {
    where: (): Promise<string> => ipcRenderer.invoke('disk-image:where'),
    move: (): Promise<string | undefined> => ipcRenderer.invoke('disk-image:move'),
  },
  daemon: {
    check: (retry?: boolean): Promise<unknown> => ipcRenderer.invoke('daemon:check', retry),
    // This app's version and the daemon's, and a restart the person asks for.
    status: (): Promise<unknown> => ipcRenderer.invoke('daemon:status'),
    restart: (): Promise<unknown> => ipcRenderer.invoke('daemon:restart'),
    checkUpdates: (): Promise<void> => ipcRenderer.invoke('app:check-updates'),
    // Shows the daemon's log in the Finder. The main process knows where it is.
    showLog: (): Promise<string | undefined> => ipcRenderer.invoke('daemon:show-log'),
    connect: (): Promise<number> => ipcRenderer.invoke('daemon:connect'),
    send: (id: number, frame: string) => ipcRenderer.send('daemon:send', id, frame),
    close: (id: number) => ipcRenderer.send('daemon:close', id),
    onFrame: (listener: (id: number, frame: string) => void) => {
      ipcRenderer.removeAllListeners('daemon:frame')
      ipcRenderer.on('daemon:frame', (_e, id: number, frame: string) => listener(id, frame))
    },
    onClosed: (listener: (id: number) => void) => {
      ipcRenderer.removeAllListeners('daemon:closed')
      ipcRenderer.on('daemon:closed', (_e, id: number) => listener(id))
    },
  },
})
