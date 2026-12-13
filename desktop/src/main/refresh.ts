// Keeps the running daemon in step with the app. An update replaces the app and the
// daemon inside it, but a daemon that was already running keeps running the old one
// until something stops it. A person with omni's command line has a second copy, and
// either may have started the daemon. This decides what to do about it and does it.
//
// It follows omni's own rule (`omni daemon`, internal/daemon/lifecycle.go): only an
// older daemon is restarted, never a newer one, and never one whose version can't be put
// in order, so the app and the command line don't take turns replacing each other. A
// restart waits until it would cut nothing off. A daemon this app started is restarted
// on its own; one the person started is restarted only when they say so. No Electron
// here, so it can be tested. sidecar.ts has the real parts.
import { compare, type Order } from './version'

export type Running = {
  version: string
  protocol: number
  // What stopping it now would cut off, a line each. undefined: it couldn't say.
  busy: string[] | undefined
}

export type Owner = {
  pid: number
  ours: boolean // started from a copy of this app, not by the person
}

export type Deps = {
  probe(): Promise<Running | undefined> // undefined: nothing answered
  owner(): Owner | undefined // who holds the daemon's lock
  agree(from: string): Promise<boolean> // may the person's own daemon be restarted?
  terminate(pid: number): void // SIGTERM, which is a clean exit
  gone(pid: number): boolean
  restart(): Promise<string | undefined> // start the bundled daemon: the version that answers, if one does
  now(): number
  sleep(ms: number): Promise<void>
}

export type Why = 'no-owner' | 'declined' | 'unreadable' | 'wont-stop' | 'wont-start' | 'came-back'

export type Outcome =
  | { kind: 'none' } // nothing is running, so startup will start the right one
  | { kind: 'current' }
  | { kind: 'newer'; version: string } // a newer daemon: leave it
  | { kind: 'unordered'; version: string } // a version that can't be put in order, such as a build from source: leave it
  | { kind: 'waiting'; from: string; busy: string[] }
  | { kind: 'restarted'; from: string }
  | { kind: 'kept'; from: string; why: Why; now?: string }

export const STOP_MS = 30_000 // as omni's stopWait: a daemon ends its runs and browsers on the way out
const POLL_MS = 100

// asked is the person pressing Restart: it needs no second yes, and it may replace a
// daemon whose version can't be ordered, as `omni daemon restart` does. It still never
// replaces a newer one, and still waits for what is working.
export async function refresh(expected: string, deps: Deps, asked = false): Promise<Outcome> {
  const seen = await deps.probe()
  if (!seen) return { kind: 'none' }
  const order = compare(seen.version, expected)
  if (order === 'same') return { kind: 'current' }
  if (order === 'newer') return { kind: 'newer', version: seen.version }
  if (order === 'unknown' && !asked) return { kind: 'unordered', version: seen.version }

  const from = seen.version
  const owner = deps.owner()
  if (!owner) return { kind: 'kept', from, why: 'no-owner' }
  if (!seen.busy) return { kind: 'kept', from, why: 'unreadable' }
  if (seen.busy.length > 0) return { kind: 'waiting', from, busy: seen.busy }
  // A daemon the person started might be the one their terminal uses. Their call.
  if (!owner.ours && !asked && !(await deps.agree(from))) return { kind: 'kept', from, why: 'declined' }

  // Asked again at the last moment, because a session may have started since.
  const again = await deps.probe()
  if (!again) return { kind: 'none' }
  if (!again.busy) return { kind: 'kept', from, why: 'unreadable' }
  if (again.busy.length > 0) return { kind: 'waiting', from, busy: again.busy }

  deps.terminate(owner.pid)
  const deadline = deps.now() + STOP_MS
  while (!deps.gone(owner.pid)) {
    if (deps.now() >= deadline) return { kind: 'kept', from, why: 'wont-stop' }
    await deps.sleep(POLL_MS)
  }
  const now = await deps.restart()
  if (now === undefined) return { kind: 'kept', from, why: 'wont-start' }
  // Whatever else starts daemons on this Mac, a service the command line installed say,
  // may have got there first.
  if (compare(now, expected) !== 'same') return { kind: 'kept', from, why: 'came-back', now }
  return { kind: 'restarted', from }
}

// untilAsked runs a check and resolves once it is done, or once it stops to ask the
// person, whichever comes first. The window waits for an old daemon of ours to be
// replaced, but not for a person to answer about theirs: until they do, the app uses the
// daemon that is running, and if they say Restart the window reconnects to the new one.
export function untilAsked(run: (asking: () => void) => Promise<unknown>): Promise<void> {
  return new Promise((done) => {
    run(() => done()).then(
      () => done(),
      () => done(),
    )
  })
}

// What to tell the person when the daemon couldn't be brought up to date. Only these
// outcomes need saying: the rest either worked, will be tried again, or were their call.
export function explain(outcome: Outcome, expected: string): { message: string; detail: string } | undefined {
  if (outcome.kind !== 'kept') return undefined
  const old = `The daemon that is running is omni ${outcome.from}, and this app is ${expected}.`
  switch (outcome.why) {
    case 'declined':
      return undefined
    case 'no-owner':
      return {
        message: 'omni couldn’t tell which daemon is running',
        detail: `${old} The daemon didn’t say which process it is, so omni left it alone. Your sessions are safe. To use the new one, quit the daemon process (or run \`omni daemon restart\` from a newer omni) and reopen omni.`,
      }
    case 'unreadable':
      return {
        message: 'The old daemon couldn’t say what it is doing',
        detail: `${old} omni left it running rather than risk cutting off a session. Your sessions are safe. To restart it anyway, run \`omni daemon restart --force\`, or quit the daemon process and reopen omni.`,
      }
    case 'wont-stop':
      return {
        message: 'The old daemon didn’t stop',
        detail: `${old} omni asked it to stop and it hadn’t after ${STOP_MS / 1000} seconds, so it was left running rather than forced. Your sessions are safe. Quit the daemon process, or restart your Mac, to finish the update.`,
      }
    case 'wont-start':
      return {
        message: 'The new daemon didn’t start',
        detail: `${old} The old one stopped and the new one didn’t come up. Your sessions are stored on disk and aren’t lost. Reopen omni to try again; its log is in ~/.omni/run/daemon.log.`,
      }
    case 'came-back':
      return {
        message: 'Something else started the daemon again',
        detail: `${old} omni stopped it, and the one that answers now is omni ${outcome.now ?? 'of another version'}. Something else on this Mac starts it, such as a service \`omni serve --install\` set up. Run \`omni daemon status\` to see what; \`omni serve --install\` from the newer omni points the service at it.`,
      }
  }
}

// DaemonStatus is what the window is told of the two copies.
export type DaemonStatus = {
  app: string // this app's version
  bundled: boolean // this app carries a daemon of its own
  daemon?: {
    version: string
    protocol: number
    protocols?: { oldest: number; newest: number }
    ours?: boolean // started by this app; undefined when that can't be told
    order: Order // the daemon's version against the app's
  }
  outcome?: Outcome // the last check, while it is about the daemon that answers
}
