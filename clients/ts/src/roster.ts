import type { OmniClient } from './client.js'
import type { ApprovalRequest, Escalation, PendingApproval, Session, WatchResult } from './generated.js'

export type Roster = {
  escalations: Map<string, Escalation>
  sessions: Map<string, Session>
  approvals: Map<string, ApprovalRequest[]> // by session; a session with none has no key
}

const group = (pending: PendingApproval[]): Map<string, ApprovalRequest[]> => {
  const by = new Map<string, ApprovalRequest[]>()
  for (const { sessionId, request } of pending) by.set(sessionId, [...(by.get(sessionId) ?? []), request])
  return by
}

const fromSnapshot = (r: WatchResult): Roster => ({
  escalations: new Map((r.escalations ?? []).map((e) => [e.id, e])),
  sessions: new Map((r.sessions ?? []).map((s) => [s.id, s])),
  approvals: group(r.approvals ?? []),
})

// followRoster keeps every session's row current, and watches again after a resync.
// A closed connection ends it: call it again on a new client.
//
// onClose is told once if the roster stops being kept: the connection closed, or a
// watch after a resync failed (the daemon didn't answer in time, or refused), in
// which case the connection may still be up. Either way, call followRoster again.
export async function followRoster(
  client: OmniClient,
  onChange: (roster: Roster) => void,
  onClose?: (error: Error) => void,
): Promise<{ stop: () => void }> {
  let roster: Roster
  let stopped = false
  let ended = false
  let opened = false // onClose is for a roster the caller has, so not before the first open is done
  let early: Error | undefined
  const end = (error: Error) => {
    if (ended || stopped) return
    if (!opened) {
      early ??= error
      return
    }
    ended = true
    unlisten()
    onClose?.(error)
  }
  const unlisten = client.onClose(end)
  let unwatch: (() => Promise<void>) | undefined
  const update = (next: Roster) => {
    roster = next
    if (!stopped) onChange(roster)
  }

  const open = async (): Promise<void> => {
    const watch = await client.watch({
      // A change replaces what's held for that session, approvals included.
      onSession: ({ session, approvals }) => {
        const sessions = new Map(roster.sessions).set(session.id, session)
        const pending = new Map(roster.approvals)
        if (approvals?.length) pending.set(session.id, approvals.map((a) => a.request))
        else pending.delete(session.id)
        update({ ...roster, sessions, approvals: pending })
      },
      // A change adds items and names the ones gone (dismissed, evicted, expired).
      onEscalations: ({ added, removed }) => {
        const escalations = new Map(roster.escalations)
        for (const id of removed ?? []) escalations.delete(id)
        for (const e of added ?? []) escalations.set(e.id, e)
        update({ ...roster, escalations })
      },
      onRemoved: ({ sessionId }) => {
        const sessions = new Map(roster.sessions)
        const pending = new Map(roster.approvals)
        sessions.delete(sessionId)
        pending.delete(sessionId)
        update({ ...roster, sessions, approvals: pending })
      },
      onResync: () => {
        if (!stopped) open().catch((error: unknown) => end(error instanceof Error ? error : new Error(String(error))))
      },
    },
    // This runs as the result arrives, so the roster is there for the first change.
    // The daemon sends none before its result, but the two can come in one read.
    (result) => {
      roster = fromSnapshot(result)
    })
    unwatch = watch.unwatch
    if (stopped) {
      void watch.unwatch().catch(() => {})
      return
    }
    onChange(roster)
  }

  await open().catch((error: unknown) => {
    unlisten() // the caller gets this error, so nothing is left to tell onClose about
    ended = true
    throw error
  })
  opened = true
  if (early) end(early)
  return {
    stop: () => {
      stopped = true
      unlisten()
      void unwatch?.().catch(() => {}) // the connection may already be gone
    },
  }
}
