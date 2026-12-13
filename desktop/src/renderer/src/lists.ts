import type { AgentCommandResult, Session } from '@ergonlabs/omni-client'

// keepWarm puts a session at the front of the ones held open, and lets go of the
// oldest past the limit (§7 of docs/design.md).
export const WARM_SESSIONS = 5

export function keepWarm(warm: string[], id: string): string[] {
  if (warm[0] === id) return warm
  return [id, ...warm.filter((w) => w !== id)].slice(0, WARM_SESSIONS)
}

// numberNeeds gives each entry in Needs you the lowest free number, and keeps it for
// as long as the entry is listed, so ⌘2 can't change under you. Past nine has none.
export function numberNeeds(numbers: ReadonlyMap<string, number>, ids: string[]): Map<string, number> {
  const next = new Map([...numbers].filter(([id]) => ids.includes(id)))
  const taken = new Set(next.values())
  for (const id of ids) {
    if (next.has(id)) continue
    for (let n = 1; n <= 9; n++) {
      if (taken.has(n)) continue
      next.set(id, n)
      taken.add(n)
      break
    }
  }
  return next
}

// startedBy finds the session a person started with the daemon's command, by the
// fields the daemon gave for it. The oldest one wins if they started two. A session's
// folders are its project's, so they cover where it runs and needn't name it.
export function startedBy(command: AgentCommandResult, sessions: Session[]): Session | undefined {
  const here = (s: Session) => (command.projectId ? s.projectId === command.projectId : s.folders?.some((f) => command.path === f.path || command.path.startsWith(`${f.path}/`)))
  return sessions.filter((s) => s.kind === command.kind && s.createdAtMs >= command.atMs && here(s)).sort((a, b) => a.createdAtMs - b.createdAtMs)[0]
}
