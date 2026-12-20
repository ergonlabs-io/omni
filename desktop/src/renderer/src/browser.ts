import type { BrowserFrameParams, BrowserInput, BrowserSignIns, BrowserSignOutResult, BrowserState, BrowserStep } from '@ergonlabs/omni-client'
import { RpcError } from '@ergonlabs/omni-client'
import type { ChromeInstallResult } from '../../main/chromeInstall'

// The pane's reach into the daemon. The browser is the daemon's Chrome: this
// draws what it streams and forwards input while the person has taken over. Every
// state and sentence here is the daemon's.
export type BrowserApi = {
  watch(handlers: { onState: (s: BrowserState) => void; onFrame: (f: BrowserFrameParams) => void }): Promise<{ state: BrowserState; stop: () => void }>
  open(url?: string): Promise<BrowserState>
  navigate(url: string): Promise<BrowserState>
  back(): Promise<BrowserState>
  forward(): Promise<BrowserState>
  reload(): Promise<BrowserState>
  selectTab(tab: number): Promise<BrowserState>
  closeTab(tab: number): Promise<BrowserState>
  takeover(): Promise<BrowserState>
  handBack(): Promise<BrowserState>
  input(events: BrowserInput[]): Promise<void>
  popOut(): Promise<void>
  resize(width: number, height: number): Promise<void>
  // The sites the project's browser keeps sign-ins for, and taking one away.
  signIns(): Promise<BrowserSignIns>
  signOut(site: string): Promise<BrowserSignOutResult>
  clearBrowser(): Promise<void>
  // Present only where the app can offer the macOS install.
  installChrome?(onLine: (line: string) => void): Promise<ChromeInstallResult>
  // A refusal already on screen, for the gallery's fixtures only.
  shownNote?: string
  // The sign-ins list open from the start, for the gallery's fixtures only.
  showSignIns?: boolean
}

// OtherSession is another session as the person knows it: its name, and a way to open
// it. The pane names the one holding the project's browser this way, never by its ID.
export type OtherSession = { label: string; open: () => void }

export const chromeNotInstalled = (e: unknown): boolean => e instanceof RpcError && e.code === 'chrome_not_installed'

export function browserAgeNotice(age: BrowserSignIns['browserAge']): string | undefined {
  if (age?.stop) return `omni’s Chrome for Testing is ${age.days} days old. Sign-ins are no longer kept and go when the browser next starts. A newer omni carries security fixes.`
  if (age?.warn) return `omni’s Chrome for Testing is ${age.days} days old. A newer omni carries security fixes.`
  return undefined
}

// addressParts splits an address for showing: the origin plainly, the rest quieter.
// A URL that doesn't parse is shown whole, as data.
export function addressParts(url: string): { origin: string; rest: string } {
  if (!url || url === 'about:blank') return { origin: '', rest: '' }
  try {
    const u = new URL(url)
    if (u.protocol !== 'http:' && u.protocol !== 'https:') return { origin: url, rest: '' }
    const rest = u.pathname + u.search + u.hash
    return { origin: u.origin, rest: rest === '/' ? '' : rest }
  } catch {
    return { origin: url, rest: '' }
  }
}

// originParts splits an origin for showing so its registrable domain can't be pushed
// out of sight: a long host such as accounts.example.com.many.labels.evil.test is drawn
// with the start cut short, never the end. The site is the host's last two labels, or
// three where the second-to-last is a common second level (co.uk, com.au), with the
// port; an address that is an IP or a single label is all site. It is a guess without
// the public suffix list, and a wrong one shows more of the host, not less.
const SECOND_LEVEL = new Set(['co', 'com', 'org', 'net', 'ac', 'gov', 'edu', 'ne', 'or', 'go'])
export function originParts(origin: string): { head: string; site: string } {
  let u: URL
  try {
    u = new URL(origin)
  } catch {
    return { head: '', site: origin }
  }
  if (u.protocol !== 'http:' && u.protocol !== 'https:') return { head: '', site: origin }
  const port = u.port ? `:${u.port}` : ''
  const labels = u.hostname.split('.')
  const ip = /^[\d.]+$/.test(u.hostname) || u.hostname.startsWith('[')
  let keep = 2
  if (labels.length >= 3 && SECOND_LEVEL.has(labels[labels.length - 2]!) && labels[labels.length - 1]!.length === 2) keep = 3
  if (ip || labels.length <= keep) return { head: `${u.protocol}//`, site: u.hostname + port }
  return { head: `${u.protocol}//${labels.slice(0, -keep).join('.')}.`, site: labels.slice(-keep).join('.') + port }
}

// typed is what a person typed in the address field, as an address. A bare host and
// port reads as http, since the browser opens only this computer for now. The daemon
// and the browser still judge it: this only saves typing.
export function typed(text: string): string {
  const t = text.trim()
  if (!t) return ''
  if (/^[a-z][a-z0-9+.-]*:/i.test(t) && !/^(localhost|127\.0\.0\.1|[\w.-]+\.localhost)(:\d+)?/i.test(t)) return t
  return `http://${t}`
}

// A step stays on screen a little after it's done, then goes.
export const STEP_LINGER_MS = 4000

export function showStep(step: BrowserStep | undefined, now: number): boolean {
  if (!step) return false
  if (step.phase === 'asking' || step.phase === 'running') return true
  // One that was refused or stopped goes at once: its words say what it was doing.
  if (step.phase !== 'done') return false
  return now - step.atMs < STEP_LINGER_MS
}

// fit is how a frame of w by h sits in a box: scaled to fit.
export function fit(w: number, h: number, boxW: number, boxH: number): { scale: number; x: number; y: number; w: number; h: number } {
  if (w <= 0 || h <= 0 || boxW <= 0 || boxH <= 0) return { scale: 0, x: 0, y: 0, w: 0, h: 0 }
  const scale = Math.min(boxW / w, boxH / h)
  const dw = w * scale
  const dh = h * scale
  // Centred across, and at the top, where a page starts.
  return { scale, x: (boxW - dw) / 2, y: 0, w: dw, h: dh }
}

// toPage turns a point in the drawn frame into the page's own pixels, or nothing if
// it's outside the frame.
export function toPage(px: number, py: number, f: { scale: number; x: number; y: number; w: number; h: number }): { x: number; y: number } | undefined {
  if (f.scale <= 0) return undefined
  const x = (px - f.x) / f.scale
  const y = (py - f.y) / f.scale
  if (px < f.x || py < f.y || px > f.x + f.w || py > f.y + f.h) return undefined
  return { x: Math.round(x), y: Math.round(y) }
}

const BUTTONS = ['left', 'middle', 'right'] as const
export const buttonOf = (n: number): string => BUTTONS[n] ?? 'left'

// A key the page should get, as Playwright names it. A character key is itself, so
// shifted letters and symbols arrive as typed.
export function keyName(e: { key: string }): string | undefined {
  if (!e.key || e.key === 'Unidentified' || e.key === 'Dead' || e.key === 'Process') return undefined
  return e.key
}

// keptUntil says until when a site's cookies are kept: a day, or until the browser
// closes for cookies that end with it.
export function keptUntil(until: number, timeZone?: string): string {
  if (!until || until <= 0) return 'until the browser closes'
  const day = new Date(until * 1000).toLocaleDateString('en-CA', { timeZone, year: 'numeric', month: '2-digit', day: '2-digit' })
  return `until ${day}`
}

// takeoverWords is what the pane says of a takeover that isn't this window's. Handing
// back works from any of the person's windows, and only by being asked.
export function takeoverWords(t: BrowserState['takeover']): string | undefined {
  if (t === 'other') return 'You have control from another window or the terminal. The agent waits until you hand it back.'
  if (t === 'left') return 'The window that took control has closed. The agent waits until you hand the browser back.'
  return undefined
}

// paneWidth keeps a width a person dragged inside what the window allows.
export const MIN_PANE = 380
export function clampWidth(w: number, windowWidth: number): number {
  const max = Math.max(MIN_PANE, windowWidth - 420)
  return Math.round(Math.min(max, Math.max(MIN_PANE, w)))
}
