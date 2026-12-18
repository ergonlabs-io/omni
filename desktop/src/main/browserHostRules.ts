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
