// What the main process needs to know with no window open: how to tell a person
// something, and whether to keep the machine awake. These stay on this Mac. Anything
// that changes what a session does belongs to the daemon instead (§4.11 of docs/design.md).
export type Level = 'banner' | 'badge' | 'off'
export type Prefs = {
  keepAwake: boolean
  keepAwakeOnBattery: boolean
  approvals: Level
  finished: Exclude<Level, 'badge'> // the badge means blocked on you, and this isn't
  sound: boolean
  bounce: boolean
}

export const DEFAULT_PREFS: Prefs = {
  keepAwake: true,
  keepAwakeOnBattery: false,
  approvals: 'banner',
  finished: 'banner',
  sound: true,
  bounce: false,
}

const bool = (v: unknown, fallback: boolean) => (typeof v === 'boolean' ? v : fallback)
const oneOf = <T extends string>(v: unknown, options: readonly T[], fallback: T): T => (options.includes(v as T) ? (v as T) : fallback)

// cleanPrefs takes what's in a file, or what the renderer sent, and keeps what's valid.
export function cleanPrefs(raw: unknown): Prefs {
  const p = (typeof raw === 'object' && raw !== null ? raw : {}) as Record<string, unknown>
  return {
    keepAwake: bool(p.keepAwake, DEFAULT_PREFS.keepAwake),
    keepAwakeOnBattery: bool(p.keepAwakeOnBattery, DEFAULT_PREFS.keepAwakeOnBattery),
    approvals: oneOf(p.approvals, ['banner', 'badge', 'off'] as const, DEFAULT_PREFS.approvals),
    finished: oneOf(p.finished, ['banner', 'off'] as const, DEFAULT_PREFS.finished),
    sound: bool(p.sound, DEFAULT_PREFS.sound),
    bounce: bool(p.bounce, DEFAULT_PREFS.bounce),
  }
}

// wantsAwake says whether to hold off idle sleep. A closed lid sleeps anyway.
export const wantsAwake = (running: boolean, prefs: Prefs, onBattery: boolean): boolean =>
  running && prefs.keepAwake && (!onBattery || prefs.keepAwakeOnBattery)
