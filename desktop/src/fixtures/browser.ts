// The browser pane's states, as the daemon would send them. Frames are from the
// mock app in scripts/mock-app, on loopback: never a real site.
import type { BrowserFrameParams, BrowserSignIns, BrowserState, BrowserStep } from '@ergonlabs/omni-client'
import { RpcError } from '@ergonlabs/omni-client'
import type { ChromeReady } from '../main/chromeReady'
import ordersFrame from './browser/orders.jpg?inline'
import signinFrame from './browser/signin.jpg?inline'
import type { BrowserApi } from '../renderer/src/browser'

const app = 'http://localhost:5281'
const base64 = (url: string) => url.slice(url.indexOf(',') + 1)

const off: BrowserState = {
  sessionId: 's',
  status: 'off',
  tabs: [],
  back: false,
  forward: false,
  takeover: 'none',
  headed: false,
  width: 0,
  height: 0,
  devServers: [],
}

const open: BrowserState = {
  ...off,
  status: 'open',
  tabs: [
    { id: 1, url: `${app}/orders?status=due`, origin: app, title: 'Fernway — Orders', agent: true, active: true },
    { id: 2, url: `${app}/signin`, origin: app, title: 'Fernway — Sign in', agent: false, active: false },
  ],
  back: true,
  // The pane's page box at its default width in a 1440 by 900 window, which is the
  // size the frames were captured at.
  width: 584,
  height: 766,
}

const step = (over: Partial<BrowserStep>): BrowserStep => ({
  text: `Reading a page on ${app}`,
  origin: app,
  class: 'read',
  phase: 'running',
  atMs: Date.now(),
  ...over,
})

export type BrowserFixture = { id: string; title: string; note: string; state: BrowserState; frame?: string; offline?: boolean; startNote?: string; signIns?: boolean | BrowserSignIns; missingChrome?: boolean; holderLabel?: string }

// A practice profile's sign-ins: loopback only, kept under Chromium's fixed key.
const practiceSignIns: BrowserSignIns = {
  sites: [
    { site: '127.0.0.1', cookies: 1, until: 1893456000 },
    { site: 'localhost', cookies: 3, until: 0 },
  ],
  osKeyed: false,
  atRest:
    "This browser is for practice sites on this computer, so its cookies are kept under Chromium's fixed key, which anything that can read the profile can undo. It never holds a real sign-in.",
}

const keyedSignIns: BrowserSignIns = {
  sites: [{ site: 'example.com', cookies: 2, until: 1893456000 }],
  osKeyed: true,
  keychainItem: 'Chromium Safe Storage',
  atRest: 'Cookies are kept under omni’s key in the macOS Keychain item Chromium Safe Storage.',
}

// Each sentence is the daemon's, word for word.
export const browserFixtures: BrowserFixture[] = [
  {
    id: 'empty',
    title: 'Empty, with a dev server',
    note: 'Nothing running yet. The daemon found a server listening on loopback from this project’s folder.',
    state: { ...off, devServers: [{ url: app, port: 5281, name: 'node' }] },
  },
  { id: 'empty-none', title: 'Empty', note: 'No dev server found, so only the address.', state: off },
  { id: 'chrome-missing', title: 'Chrome for Testing missing', note: 'The daemon asks for Chrome for Testing. The preview install only changes this fixture.', state: off, missingChrome: true, signIns: true },
  { id: 'age-warn', title: 'Chrome getting old', note: 'A newer omni carries security fixes.', state: open, frame: ordersFrame, signIns: { ...keyedSignIns, browserAge: { days: 65, warn: true, stop: false } } },
  { id: 'age-stop', title: 'Chrome too old to keep sign-ins', note: 'Sign-ins go when the browser next starts.', state: open, frame: ordersFrame, signIns: { ...keyedSignIns, browserAge: { days: 100, warn: true, stop: true } } },
  { id: 'other-key', title: 'Cookies under another key', note: 'Clearing asks first, then reloads the sign-ins.', state: off, signIns: { ...keyedSignIns, sites: [], otherKey: true, atRest: 'This browser’s cookies are under a key that isn’t omni’s own. Clear the project’s browser to start again.' } },
  { id: 'starting', title: 'Starting', note: 'The daemon is launching Chrome.', state: { ...off, status: 'starting' } },
  { id: 'browsing', title: 'Browsing', note: 'Two tabs: the agent’s, marked, and one the person opened. The address shows the origin plainly.', state: open, frame: ordersFrame },
  {
    id: 'agent-step',
    title: 'Agent step',
    note: 'The step is in the daemon’s words, from the action the policy judged. The ring shows where it clicked. Stop is the session’s interrupt.',
    state: { ...open, step: step({ text: `Submitting something on ${app}`, class: 'submit', point: { x: 477, y: 287 } }) },
    frame: ordersFrame,
  },
  {
    id: 'approval',
    title: 'Waiting for approval',
    note: 'The same words as the approval card, which is in the chat.',
    state: { ...open, step: step({ text: `Submit, send or publish something on ${app}`, class: 'submit', phase: 'asking', point: { x: 477, y: 287 } }) },
    frame: ordersFrame,
  },
  {
    id: 'taken-over',
    title: 'Taken over',
    note: 'The person has control: input goes to Chrome, the agent waits and gets nothing.',
    state: { ...open, takeover: 'you', tabs: (open.tabs ?? []).map((t) => ({ ...t, active: t.id === 2 })) },
    frame: signinFrame,
  },
  {
    id: 'held-elsewhere',
    title: 'Taken over elsewhere',
    note: 'The person took control from the terminal (omni browser signin) or another window. Any of their windows can hand it back.',
    state: { ...open, takeover: 'other' },
    frame: signinFrame,
  },
  {
    id: 'held-left',
    title: 'Takeover left',
    note: 'The window that took control closed. Closing never hands back: the agent waits until the person says so.',
    state: { ...open, takeover: 'left' },
    frame: signinFrame,
  },
  {
    id: 'no-takeover',
    title: 'Can’t be taken over',
    note: 'The daemon says beforehand why a takeover would be refused, so Take over is off and the sentence shows.',
    state: { ...open, takeoverRefusal: 'This browser keeps no sign-ins, so it can’t be taken over: there would be nothing for you to sign in to.' },
    frame: ordersFrame,
  },
  {
    id: 'sign-ins',
    title: 'Sign-ins',
    note: 'The sites the project’s browser keeps cookies for, never a cookie itself, with how they are kept on disk.',
    state: open,
    frame: ordersFrame,
    signIns: true,
  },
  {
    id: 'busy',
    title: 'Another session’s turn',
    note: 'A project has one browser. This pane watches it while another session’s agent acts, named by its title, never its ID, until its turn ends.',
    state: { ...open, holder: 'ses_7Hk2pQ', step: step({ text: `Going to ${app}`, class: 'navigate' }) },
    frame: ordersFrame,
    holderLabel: 'Find the museum map',
  },
  {
    id: 'busy-unknown',
    title: 'Another session’s turn, not listed',
    note: 'The session holding the browser isn’t in this window’s list, so the pane says only that another session has it.',
    state: { ...open, holder: 'ses_7Hk2pQ', step: step({ text: `Going to ${app}`, class: 'navigate' }) },
    frame: ordersFrame,
  },
  {
    id: 'refused',
    title: 'Refused by the rule',
    note: 'A peer’s wake started this session, and such a session has no browser. The daemon’s sentence.',
    state: {
      ...off,
      status: 'refused',
      text: "a browser isn't available to this session: a session started by a wake has no browser",
    },
  },
  {
    id: 'typed-refused',
    title: 'An address refused',
    note: 'The browser’s own level, for an address a person typed, as for the agent’s.',
    state: open,
    frame: ordersFrame,
    startNote: 'At this level the browser opens only sites on this computer: localhost or 127.0.0.1.',
  },
  { id: 'stopped', title: 'Stopped', note: 'Chrome went away by itself.', state: { ...off, status: 'stopped', text: 'The browser stopped by itself. Open a page to start it again.' } },
  { id: 'disconnected', title: 'Disconnected', note: 'The app lost the daemon. The browser runs on in omni.', state: open, offline: true },
]

// fixtureBrowser answers like the daemon would, with nothing behind it.
export function fixtureBrowser(f: BrowserFixture): BrowserApi {
  let state = f.state
  let missingChrome = !!f.missingChrome
  let signIns = typeof f.signIns === 'object' ? f.signIns : practiceSignIns
  const checkChrome = () => {
    if (missingChrome) throw new RpcError(-32000, 'Chrome for Testing is not installed. Install it to use this project’s browser.', { code: 'chrome_not_installed' })
  }
  const same = async () => { checkChrome(); return state }
  return {
    shownNote: f.startNote,
    watch: async ({ onFrame }) => {
      if (f.frame) {
        const frame: BrowserFrameParams = { subscriptionId: 'sub', tab: 1, data: base64(f.frame), width: f.state.width, height: f.state.height, seq: 1 }
        setTimeout(() => onFrame(frame), 0)
      }
      return { state, stop: () => {} }
    },
    open: same,
    navigate: async (url) => {
      if (!/^https?:\/\/(localhost|127\.0\.0\.1)(:|\/|$)/.test(url)) throw new Error('At this level the browser opens only sites on this computer: localhost or 127.0.0.1.')
      return state
    },
    back: same,
    forward: same,
    reload: same,
    selectTab: async (tab) => (state = { ...state, tabs: (state.tabs ?? []).map((t) => ({ ...t, active: t.id === tab })) }),
    closeTab: async (tab) => (state = { ...state, tabs: (state.tabs ?? []).filter((t) => t.id !== tab) }),
    takeover: async () => (state = { ...state, takeover: 'you' }),
    handBack: async () => (state = { ...state, takeover: 'none' }),
    input: async () => {},
    popOut: async () => {},
    resize: async () => {},
    signIns: async () => { checkChrome(); return signIns },
    // Signing out closes the tab the fixture has open on the site, as the browser does.
    signOut: async (site) => ({ site, removed: (practiceSignIns.sites ?? []).find((s) => s.site === site)?.cookies ?? 0, storage: 0, tabsClosed: 1 }),
    clearBrowser: async () => { signIns = { ...keyedSignIns, sites: [] } },
    installChrome: f.missingChrome ? async (onLine) => {
      onLine('Preview download complete.')
      missingChrome = false
      return { ok: true, output: 'Chrome for Testing is installed.' }
    } : undefined,
    showSignIns: !!f.signIns,
  }
}

// omni's browser made ready (main/chromeReady.ts), each state its note shows.
export const chromeReadyFixtures: { id: string; title: string; state: ChromeReady }[] = [
  { id: 'chrome-offer-missing', title: 'Not downloaded', state: { state: 'offer', want: 'missing' } },
  { id: 'chrome-offer-changed', title: 'Chrome for Testing changed', state: { state: 'offer', want: 'changed' } },
  { id: 'chrome-starting', title: 'Starting the download', state: { state: 'installing' } },
  { id: 'chrome-downloading', title: 'Downloading', state: { state: 'installing', line: 'Downloaded 80 of 200 MB.' } },
  { id: 'chrome-ready', title: 'Ready', state: { state: 'ready' } },
  {
    id: 'chrome-failed',
    title: 'Failed',
    state: { state: 'failed', output: 'omni: storage.googleapis.com can’t be reached: dial tcp: lookup storage.googleapis.com: no such host. Nothing was installed.' },
  },
]
