// The first time the window closes while sessions run, say once what that does and how
// to quit. There's no Electron here, so the rules can be tested. index.ts does the rest.
import { readFileSync, renameSync, writeFileSync } from 'node:fs'

export const CLOSE_NOTE = {
  message: 'omni keeps running your sessions',
  detail:
    'Closing this window doesn’t stop anything. Your sessions run in omni’s daemon, which keeps going in the background, and omni still tells you when one needs you.\n\n' +
    'To quit omni completely, choose omni ▸ Quit omni (⌘Q). That ends the notifications, but the daemon and your sessions carry on. To end a turn, press Stop in its session.\n\n' +
    'You’ll only see this once.',
  button: 'Got it',
} as const

export type CloseDeps = {
  running(): boolean // a session has a turn open
  seen(): boolean
  markSeen(): void
  quitting(): boolean // ⌘Q closes the window too, and that isn't a close to explain
  show(): Promise<void>
}

// needsNote: a close that has the note to give.
export const needsNote = (d: CloseDeps): boolean => !d.quitting() && d.running() && !d.seen()

// explain returns true when it showed the note, so the caller knows to finish the close
// afterwards. It's marked seen first, so a note that crashes, or a window killed under
// it, is still never shown twice.
export async function explain(d: CloseDeps): Promise<boolean> {
  if (!needsNote(d)) return false
  d.markSeen()
  try {
    await d.show()
  } catch {
    // The window closes either way.
  }
  return true
}

const file = (dir: string) => `${dir}/first-close.json`

export function noteSeen(dir: string): boolean {
  try {
    return JSON.parse(readFileSync(file(dir), 'utf8'))?.shown === true
  } catch {
    return false
  }
}

export function markNoteSeen(dir: string): void {
  try {
    const tmp = `${file(dir)}.tmp`
    writeFileSync(tmp, JSON.stringify({ shown: true, at: new Date().toISOString() }))
    renameSync(tmp, file(dir))
  } catch {
    // If it can't be written it may show again, which is better than hiding what it says.
  }
}
