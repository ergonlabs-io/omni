// A quit that has begun ends within a few seconds, whatever a window or helper is doing.
// A quit was once seen to leave a blank window and ignore SIGTERM with the main thread idle,
// so a person had to force-quit. Electron also turns SIGTERM into an ordinary quit, which
// with a session working puts up a note nobody may be there to answer. So a quit always
// ends: a few seconds once it is really going ahead, and half a minute at most while a note
// waits for a person. Sessions belong to the daemon, so leaving early stops nothing. No
// Electron here, so it can be tested.
export const QUIT_GRACE_MS = 5000
export const NOTE_GRACE_MS = 30_000

type Timers = {
  // set returns what takes the countdown back.
  set(fn: () => void, ms: number): (() => void) | void
}

const plain: Timers = {
  set: (fn, ms) => {
    const t = setTimeout(fn, ms)
    return () => clearTimeout(t)
  },
}

export function quitWatchdog(leave: () => void, timers: Timers = plain, now: () => number = Date.now) {
  let deadline = Infinity
  let undo: (() => void)[] = []
  return {
    // arm counts down to leaving. A later call only counts if it ends sooner than what is
    // already running, so a quit that goes ahead after its note shortens the wait and
    // nothing ever lengthens it.
    arm(ms: number = QUIT_GRACE_MS): boolean {
      const at = now() + ms
      if (at >= deadline) return false
      deadline = at
      const cancel = timers.set(leave, ms)
      if (cancel) undo.push(cancel)
      return true
    },
    // disarm is for a quit the person called off.
    disarm() {
      for (const cancel of undo) cancel()
      undo = []
      deadline = Infinity
    },
    get armed() {
      return deadline !== Infinity
    },
  }
}

// A timer in this process may not run while a dialog holds the window (a quit by SIGTERM
// with a note up was seen to sit for minutes, the main thread idle), so a last resort lives
// outside the process: a small shell that waits, and only if this same program is still
// running with this id (an id can be reused) stops it for good. It writes nothing and
// takes its numbers as arguments, never in its text.
export const BACKSTOP = `end=$(( $(date +%s) + $3 ))
while kill -0 "$1" 2>/dev/null; do
  if [ "$(date +%s)" -ge "$end" ]; then
    ps -o command= -p "$1" | grep -qF -- "$2" && kill -9 "$1"
    exit 0
  fi
  sleep 1
done`

export type Spawn = (command: string, args: string[], options: { detached: true; stdio: 'ignore' }) => { unref(): void; kill?(): unknown }

// backstop returns what stops it, for a quit that was called off.
export function backstop(spawn: Spawn, pid: number, exe: string, seconds: number): () => void {
  try {
    const child = spawn('/bin/sh', ['-c', BACKSTOP, 'sh', String(pid), exe, String(Math.max(1, Math.ceil(seconds)))], { detached: true, stdio: 'ignore' })
    child.unref()
    return () => void child.kill?.()
  } catch {
    // The in-process timer is still there.
    return () => {}
  }
}
