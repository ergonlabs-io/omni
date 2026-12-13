import type { Roster, Session } from '@ergonlabs/omni-client'
import type { Prefs } from './prefs'

export type Alert = { sessionId: string; kind: 'approval' | 'finished' | 'failed' }

const busy = (s: Session | undefined) => s?.state === 'running' || s?.state === 'requires_action'

// alerts is what changed between two views of the roster that a person would want to
// hear about. Everything already there when the app starts is old news. A turn
// someone interrupted isn't news either: they did it.
export function alerts(before: Roster | undefined, after: Roster): Alert[] {
  if (!before) return []
  const out: Alert[] = []
  for (const [sessionId, requests] of after.approvals) {
    const known = new Set((before.approvals.get(sessionId) ?? []).map((r) => r.approvalId))
    if (requests.some((r) => !known.has(r.approvalId))) out.push({ sessionId, kind: 'approval' })
  }
  for (const [sessionId, session] of after.sessions) {
    if (!busy(before.sessions.get(sessionId)) || busy(session)) continue
    const outcome = session.lastTurn?.outcome
    if (outcome === 'completed') out.push({ sessionId, kind: 'finished' })
    else if (outcome === 'failed') out.push({ sessionId, kind: 'failed' })
  }
  return out
}

// A fixed sentence, and only a name someone chose. A prompt-derived title is agent
// or pasted text, and it would reach the lock screen (§6 of docs/design.md).
export function alertText(alert: Alert, session: Session | undefined): string {
  const who = session?.title.source === 'name' && session.title.text ? session.title.text : 'A session'
  switch (alert.kind) {
    case 'approval':
      return `${who} needs your approval`
    case 'finished':
      return `${who} finished`
    case 'failed':
      return `${who} failed`
  }
}

export const pendingApprovals = (roster: Roster): number =>
  [...roster.approvals.values()].reduce((n, requests) => n + requests.length, 0)

// showsBanner says whether an alert reaches the screen, or only the badge or nothing.
export const showsBanner = (alert: Alert, prefs: Prefs): boolean =>
  (alert.kind === 'approval' ? prefs.approvals : prefs.finished) === 'banner'

// badgeCount is pending approvals, unless a person turned approvals off.
export const badgeCount = (roster: Roster, prefs: Prefs): number => (prefs.approvals === 'off' ? 0 : pendingApprovals(roster))

export const anyRunning = (roster: Roster): boolean => [...roster.sessions.values()].some((s) => s.state === 'running')
