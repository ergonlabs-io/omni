import { app, BrowserWindow, dialog } from 'electron'
import type { About } from './ask'
import { type DaemonStatus, explain, type Outcome, refresh, untilAsked } from './refresh'
import { aboutDaemon, refreshDeps } from './sidecar'
import { compare } from './version'

// The daemon a person's sessions run in should be the version of the app that opens it.
// It is checked when the app first finds a daemon, and again every so often while one
// is waiting for its sessions to finish. What it found is kept for the window to show.
const RETRY_MS = 30_000

let running: Promise<Outcome> | undefined
let timer: ReturnType<typeof setTimeout> | undefined
let first: Promise<void> | undefined
let last: Outcome | undefined
let asking: (() => void) | undefined // the first check has stopped to ask the person
const told = new Set<string>() // one explanation per daemon and reason, not one per check
const declined = new Set<string>() // versions of the person's daemon they said Keep to, this launch

const say = (options: Electron.MessageBoxOptions) => {
  const parent = BrowserWindow.getAllWindows()[0]
  return parent ? dialog.showMessageBox(parent, options) : dialog.showMessageBox(options)
}

// agree asks before restarting a daemon the person started, which their terminal may be
// using. Once per version: a Keep stands until the app is opened again.
async function agree(from: string): Promise<boolean> {
  if (declined.has(from)) return false
  asking?.()
  const choice = await say({
    type: 'question',
    message: `Restart the daemon with omni ${app.getVersion()}?`,
    detail: `The daemon running now is omni ${from}, older than this app (${app.getVersion()}). It was started outside this app, probably by omni’s command line. Nothing is working in it, so a restart cuts nothing off: your sessions are kept and come back. Keep it, and this app goes on using it as far as it can.`,
    buttons: ['Restart', 'Keep it'],
    defaultId: 0,
    cancelId: 1,
  })
  if (choice.response === 0) return true
  declined.add(from)
  return false
}

const deps = { ...refreshDeps, agree }

async function once(asked = false): Promise<Outcome> {
  const outcome = await refresh(app.getVersion(), deps, asked)
  last = outcome
  clearTimeout(timer)
  timer = undefined
  if (outcome.kind === 'waiting') {
    console.log(`daemon ${outcome.from} is older than ${app.getVersion()}; it stays until this is done: ${outcome.busy.join('; ')}`)
    timer = setTimeout(() => void check(), RETRY_MS)
  } else if (outcome.kind === 'restarted') {
    console.log(`daemon ${outcome.from} replaced by ${app.getVersion()}`)
  } else if (outcome.kind === 'kept' && !asked) {
    const why = explain(outcome, app.getVersion())
    const key = `${outcome.from}/${outcome.why}`
    if (why && !told.has(key)) {
      told.add(key)
      console.warn(`${why.message}: ${why.detail}`)
      void say({ type: 'warning', message: why.message, detail: why.detail, buttons: ['OK'] })
    }
  }
  return outcome
}

// One check at a time.
function check(asked = false): Promise<Outcome> {
  running ??= once(asked).finally(() => {
    running = undefined
  })
  return running
}

// settled resolves once this launch has dealt with an old daemon, so the window doesn't
// connect to one that is about to be replaced. It looks only the first time. It doesn't
// wait for the person to answer about a daemon they started: the window uses that one
// meanwhile (untilAsked).
export function settled(): Promise<void> {
  if (!app.isPackaged) return Promise.resolve() // run from source there is no bundled daemon
  first ??= untilAsked((ask) => {
    asking = ask
    return check()
  })
  return first
}

// daemonStatus is what the window shows of the two copies: this app's version, the
// daemon's, which is older, and what is holding a restart back.
export async function daemonStatus(): Promise<DaemonStatus> {
  const seen: About | undefined = await aboutDaemon()
  const owner = seen ? refreshDeps.owner() : undefined
  return {
    app: app.getVersion(),
    bundled: app.isPackaged,
    daemon: seen ? { ...seen, ours: owner?.ours, order: compare(seen.version, app.getVersion()) } : undefined,
    // Only while it still describes the daemon that answers.
    outcome: last && seen && 'from' in last && last.from === seen.version ? last : undefined,
  }
}

// restartNow is the person pressing Restart: on the protocol screen, or in Settings. It
// follows the same rule, so it never replaces a newer daemon and never cuts work off.
export async function restartNow(): Promise<{ outcome?: Outcome; problem?: string }> {
  if (!app.isPackaged) return { problem: 'This copy of omni runs from source and has no daemon of its own. Restart the daemon with `omni daemon restart`.' }
  const outcome = await check(true)
  switch (outcome.kind) {
    case 'restarted':
    case 'current':
    case 'none':
      return { outcome }
    case 'newer':
      return { outcome, problem: `The daemon is omni ${outcome.version}, newer than this app (${app.getVersion()}), so omni won’t replace it. Update this app instead.` }
    case 'waiting':
      return { outcome, problem: `Not restarted, because it would cut this off: ${outcome.busy.join('; ')}.` }
    case 'unordered':
      return { outcome, problem: `omni can’t tell whether ${outcome.version} is older than this app.` }
    case 'kept':
      return { outcome, problem: explain(outcome, app.getVersion())?.detail ?? 'The daemon was left as it is.' }
  }
}
