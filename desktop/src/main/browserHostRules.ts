import type { WebPreferences } from 'electron'

// The rules `omni Browser` holds pages to (browserHost.ts), free of Electron values so a
// test can check them without a browser.

// HOST_EXECUTABLE is the program's name in Contents/MacOS. entry.ts runs the browser only
// in it, and never in the app's own binary.
export const HOST_EXECUTABLE = 'omni Browser'

// HOST_SWITCH is what the browser driver adds to `omni Browser`'s command line. The host
// refuses to run without it, and the app's own binary refuses to start with it.
export const HOST_SWITCH = '--omni-browser-host'

// CONTROL_TITLE starts the control page's title; the version follows, so the driver can
// refuse a browser from another release of omni than the daemon's.
export const CONTROL_TITLE = 'omni-browser-host'

// QUEUE_MAX bounds the notes waiting on the control page for the driver to read.
export const QUEUE_MAX = 16

// What every page gets. No preload and no Node, in Chromium's sandbox, as in Chrome. Electron
// has no headless mode, so what Chrome's headless shell never shows is turned off here:
// dialogs with a page's words (alert, confirm, beforeunload) and a window that takes focus.
export const WEB_PREFERENCES: WebPreferences = Object.freeze({
  sandbox: true,
  contextIsolation: true,
  nodeIntegration: false,
  nodeIntegrationInSubFrames: false,
  nodeIntegrationInWorker: false,
  webviewTag: false,
  webSecurity: true,
  allowRunningInsecureContent: false,
  experimentalFeatures: false,
  spellcheck: false,
  navigateOnDragDrop: false,
  disableDialogs: true,
  autoplayPolicy: 'user-gesture-required',
  // Hidden tabs still paint, so the driver's frames and screenshots have something to show.
  paintWhenInitiallyHidden: true,
  backgroundThrottling: false,
})

// The window every tab and the control page live in: never shown, never focused.
export const WINDOW = Object.freeze({ show: false, focusable: false, skipTaskbar: true, width: 1280, height: 800 })

// A note on the control page, for the driver: a tab the host opened for it, or a window a
// page tried to open, which the host refused.
export type Note = { tab: number } | { url: string; opener: number; post: boolean }

// SANDBOX is a content policy every document the host loads is given: Chromium's sandbox
// flags for a frame, with everything a page needs and nothing that is modal. Electron
// answers print(), from window.print, document.execCommand('print') or a fresh frame's
// window alike, with the system's print panel on the person's screen, and has no hook to
// stop it; a document without allow-modals can't print at all, and the frames it makes
// inherit that. The origin stays the site's (allow-same-origin), so cookies and storage
// are as they were. Dialogs are off already (disableDialogs), so this takes nothing more.
export const SANDBOX =
  'sandbox allow-scripts allow-same-origin allow-forms allow-popups allow-downloads ' +
  'allow-top-navigation allow-top-navigation-by-user-activation allow-pointer-lock allow-presentation allow-orientation-lock allow-storage-access-by-user-activation'

// DOCUMENTS are the responses Electron names that become a document: a tab's, a frame's,
// and an object's or embed's.
const DOCUMENTS = new Set(['mainFrame', 'subFrame', 'object'])

// BLINK_OFF are the web platform's parts a page never gets here: the File System Access
// pickers, which would put a file panel on the person's screen whenever the driver's
// DevTools interception doesn't hold (a frame not yet watched, say).
export const BLINK_OFF = ['FileSystemAccessLocal']

// FEATURES_OFF are Chromium features the host runs without: Signed HTTP Exchanges, whose
// inner response becomes a document with headers no onHeadersReceived saw, so without
// SANDBOX. Any response that is one is refused as well (refused).
export const FEATURES_OFF = ['SignedHTTPExchange']

export function hostRules(o: { version: string }) {
  return {
    controlTitle: `${CONTROL_TITLE} ${o.version}`,
    webPreferences: WEB_PREFERENCES,
    window: WINDOW,
    webrtcPolicy: 'disable_non_proxied_udp' as const,
    // mayOpen: only the control page opens a window, and only an empty one with no opener,
    // which the driver then sends where it was asked to. A page's window.open, a link's
    // target and a form's target are all refused here, as Electron has no popup blocker;
    // the driver decides whether to open the address itself.
    mayOpen(fromControl: boolean, url: string, features: string): boolean {
      return fromControl && url === 'about:blank' && features.split(',').some((f) => f.trim().toLowerCase() === 'noopener')
    },
    // mayNavigate: the control page never leaves about:blank. Pages go only to the web; a
    // frame may also hold what a page makes itself (about:, blob:, data:), as in Chrome,
    // where a top-level data: page is refused already. Anything else (file:, chrome:, mailto:,
    // a scheme another app claims) is refused, so nothing here hands a page to another app.
    mayNavigate(url: string, mainFrame: boolean, control: boolean): boolean {
      if (control) return false
      let u: URL
      try {
        u = new URL(url)
      } catch {
        return false
      }
      if (u.protocol === 'http:' || u.protocol === 'https:') return true
      if (url === 'about:blank') return true
      return !mainFrame && (u.protocol === 'about:' || u.protocol === 'blob:' || u.protocol === 'data:')
    },
    // note is what the driver reads: numbers and a capped address, never more than it needs.
    note(n: Note): Note {
      if ('tab' in n) return { tab: Number(n.tab) | 0 }
      return { url: String(n.url).slice(0, 4096), opener: Number(n.opener) | 0, post: Boolean(n.post) }
    },
    // push is the script that puts a note on the control page's list. The note is JSON
    // inside a JSON string, so nothing a page wrote runs as code there. A page's windows
    // are capped, so a page that opens them in a loop grows nothing; the driver's own tabs
    // are not, so such a page can't make the driver lose count of them.
    push(n: Note): string {
      const line = JSON.stringify(JSON.stringify(this.note(n)))
      const room = 'tab' in n ? 'true' : `q.filter((s) => !s.startsWith('{"tab"')).length < ${QUEUE_MAX}`
      return `(() => { const q = (window.__omniNotes ||= []); if (${room}) q.push(${line}); return 0 })()`
    },
    // headers is what the host makes of a response's headers: asFile, then, for anything
    // that becomes a document, SANDBOX beside whatever policy the site sent. Policies are
    // enforced together, so the site's own can only add to it.
    headers(resourceType: string, headers: Record<string, string[]> | undefined): Record<string, string[]> | undefined {
      const out = this.asFile(resourceType, headers)
      if (!DOCUMENTS.has(resourceType)) return out
      const next: Record<string, string[]> = { ...(out ?? {}) }
      const key = Object.keys(next).find((k) => k.toLowerCase() === 'content-security-policy') ?? 'Content-Security-Policy'
      next[key] = [...(next[key] ?? []), SANDBOX]
      return next
    },
    // blinkOff is --disable-blink-features as the host runs with it: whatever the driver
    // passed, and BLINK_OFF.
    blinkOff(given: string): string {
      const have = given.split(',').map((f) => f.trim()).filter(Boolean)
      return [...have, ...BLINK_OFF.filter((f) => !have.includes(f))].join(',')
    },
    // featuresOff is --disable-features as the host runs with it: whatever the driver
    // passed, and FEATURES_OFF.
    featuresOff(given: string): string {
      const have = given.split(',').map((f) => f.trim()).filter(Boolean)
      return [...have, ...FEATURES_OFF.filter((f) => !have.includes(f))].join(',')
    },
    // refused is a response the host cancels whatever it is for: a Signed HTTP Exchange,
    // of any resource type, as a prefetched one can become a document later.
    refused(headers: Record<string, string[]> | undefined): boolean {
      if (!headers) return false
      // A value can join types with commas, the last of which Chromium uses: any of them
      // being one is enough.
      return Object.entries(headers).some(([k, v]) => k.toLowerCase() === 'content-type' && v.some((t) => t.split(',').some((one) => (one.split(';')[0] ?? '').trim().toLowerCase() === 'application/signed-exchange')))
    },
    // relaunch is how a LaunchServices request the host was given goes to the app: the
    // host carries the app's bundle identifier (it is a program in the app's own bundle),
    // so with the browser running, opening omni from the Finder, the Dock or Spotlight
    // reaches it rather than starting the app. `open -n` on the bundle starts the app's
    // own program from LaunchServices, in the person's own environment, not the host's.
    // Null where the host isn't in a bundle (a test's).
    relaunch(execPath: string): { command: string; args: string[] } | null {
      const parts = execPath.split('/')
      if (parts.length < 4 || parts.at(-2) !== 'MacOS' || parts.at(-3) !== 'Contents' || !parts.at(-4)!.endsWith('.app')) return null
      return { command: '/usr/bin/open', args: ['-n', parts.slice(0, -3).join('/')] }
    },
    // asFile is a top-level page's response headers, with a PDF made a download. Chrome
    // shows a PDF in its viewer unless the profile says to save it (the driver sets that
    // for Chrome), and Electron has no such setting, so a PDF here is an attachment
    // instead: the driver then keeps it if a person said yes to that download, and
    // cancels it otherwise. Only a tab's own document is changed: a PDF in a frame or
    // an embed still opens Electron's viewer there. Anything else is left as the site
    // sent it.
    asFile(resourceType: string, headers: Record<string, string[]> | undefined): Record<string, string[]> | undefined {
      if (resourceType !== 'mainFrame' || !headers) return headers
      const type = Object.entries(headers).find(([k]) => k.toLowerCase() === 'content-type')?.[1]?.[0] ?? ''
      if ((type.split(';')[0] ?? '').trim().toLowerCase() !== 'application/pdf') return headers
      const out: Record<string, string[]> = {}
      let disposition = ''
      for (const [k, v] of Object.entries(headers)) {
        if (k.toLowerCase() === 'content-disposition') disposition = v[0] ?? ''
        else out[k] = v
      }
      // The site's file name stays, if it gave one; only how it is shown changes.
      const rest = disposition.replace(/^\s*(inline|attachment)\s*(;|$)/i, '').trim()
      out['Content-Disposition'] = [rest ? `attachment; ${rest}` : 'attachment']
      return out
    },
    // egressReady says the driver started the browser the way the egress rules need: a
    // proxy for everything, loopback included (Chromium otherwise sends loopback straight
    // out, and a name rule can't stop an address). Without both, the browser doesn't start.
    egressReady(proxyServer: string, bypassList: string): boolean {
      return proxyServer.trim() !== '' && bypassList.split(/[;,]/).some((b) => b.trim() === '<-loopback>')
    },
  }
}
