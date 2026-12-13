// The startup check: is a daemon answering, and if not, can this app start its own?
// There's no Electron here, so every path can be tested. sidecar.ts does the real work.

export type Check =
  | { state: 'answering' } // a daemon said hello, whoever started it
  | { state: 'unreachable' } // nothing answers, and this build has no daemon: `npm run dev`
  | { state: 'diskimage' } // nothing answers, and this app is running from a mounted disk image, so it starts nothing
  | { state: 'damaged' | 'stuck' | 'failed'; detail: string }

export type Exit = {
  code: number | null
  signal: string | null
  unrunnable?: string // the binary couldn't be run at all
  reason?: string // it never got as far as running
}

export type Daemon = {
  exited: Promise<Exit> // the process is gone, or never ran
  stop(): void
  log(): string // what it has written since it started
}

export type Deps = {
  answering(): Promise<boolean>
  bundled(): boolean | undefined // undefined when this build has no daemon at all
  start(): Daemon
  fromImage?(): boolean // running from a mounted disk image: a daemon started here dies when it's ejected
  now(): number
  sleep(ms: number): Promise<void>
}

const POLL_MS = 100
export const START_MS = 15_000
// A daemon that dies this soon after we started it would die again. Restarting it for
// ever would hide the reason, so it stops here until someone presses the button.
export const CRASH_MS = 30_000

const DAEMON_RUNNING = 'daemon already running' // ErrRunning, in internal/daemon

const lastLines = (text: string, n = 12) => text.trim().split('\n').slice(-n).join('\n')

const howItEnded = (exit: Exit) =>
  exit.reason ?? (exit.signal ? `It was stopped by ${exit.signal}.` : `It exited with code ${exit.code ?? 'unknown'}.`)

async function start(deps: Deps): Promise<Check> {
  const daemon = deps.start()
  let exit: Exit | undefined
  void daemon.exited.then((e) => (exit = e))

  const deadline = deps.now() + START_MS
  while (deps.now() < deadline) {
    if (await deps.answering()) return { state: 'answering' }
    if (exit?.unrunnable) return { state: 'damaged', detail: exit.unrunnable }
    // Losing the lock may only mean someone else is starting one, so that gets the
    // whole wait. Any other exit is the end of it.
    if (exit && !daemon.log().includes(DAEMON_RUNNING)) {
      return { state: 'failed', detail: lastLines(daemon.log()) || howItEnded(exit) }
    }
    await deps.sleep(POLL_MS)
  }
  if (exit) return { state: 'stuck', detail: lastLines(daemon.log()) }
  // This one is ours, and left running it would hold the lock against the next try.
  daemon.stop()
  return { state: 'failed', detail: lastLines(daemon.log()) || `It didn't answer in ${START_MS / 1000}s.` }
}

// startupCheck returns the check. A retry is someone asking to try again. Without one
// a failure stands, and the check only looks for a daemon that has appeared since.
export function startupCheck(deps: Deps): (retry?: boolean) => Promise<Check> {
  let running: Promise<Check> | undefined
  let failure: Check | undefined
  let startedAt: number | undefined

  const check = async (retry: boolean): Promise<Check> => {
    if (await deps.answering()) {
      failure = undefined
      return { state: 'answering' }
    }
    // Not a failure to remember: moving the app is what clears it, and that's a new launch.
    if (deps.fromImage?.()) return { state: 'diskimage' }
    if (failure && !retry) return failure
    const bundled = deps.bundled()
    if (bundled === undefined) return { state: 'unreachable' }
    if (!bundled) return (failure = { state: 'damaged', detail: "The daemon isn't in the app, or can't be run." })
    if (!retry && startedAt !== undefined && deps.now() - startedAt < CRASH_MS) {
      return (failure = { state: 'failed', detail: 'It started, then stopped soon after.' })
    }
    startedAt = deps.now()
    const result = await start(deps)
    failure = result.state === 'answering' ? undefined : result
    return result
  }

  // The window and the notifications both ask, and there must only be one start.
  return (retry = false) => {
    running ??= check(retry).finally(() => {
      running = undefined
    })
    return running
  }
}
