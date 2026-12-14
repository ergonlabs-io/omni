import { isKind, type LogState, type Session } from '@ergonlabs/omni-client'

// What a person is told about money. The daemon works out every figure, at list price,
// so these are all "about". A figure with a call it has no price for is absent there,
// and here nothing is said at all.

// costWords is an amount in US dollars, or nothing for none.
export function costWords(usd: number | null | undefined): string | undefined {
  if (usd == null || !(usd > 0)) return undefined
  if (usd < 0.01) return 'less than 1¢'
  const cents = Math.round(usd * 100)
  if (cents < 100) return `about ${cents}¢`
  return `about $${(cents / 100).toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`
}

// treeSpend is what a session and the subtasks under it have cost.
export function treeSpend(session: Session, all: Iterable<Session>): number | undefined {
  const children = new Map<string, Session[]>()
  for (const s of all) {
    if (s.parent) children.set(s.parent.session, [...(children.get(s.parent.session) ?? []), s])
  }
  let total = 0
  const seen = new Set<string>()
  const queue = [session]
  for (let s = queue.pop(); s; s = queue.pop()) {
    if (seen.has(s.id)) continue
    seen.add(s.id)
    if (s.spend) {
      if (s.spend.usd == null) return undefined
      total += s.spend.usd
    }
    queue.push(...(children.get(s.id) ?? []))
  }
  return total
}

// todaySpend is what every session has cost today. A session's figure for today is as of
// its last change, so one that hasn't changed since before today has spent nothing in it.
export function todaySpend(sessions: Iterable<Session>, now: number = Date.now()): number | undefined {
  const midnight = new Date(now).setHours(0, 0, 0, 0)
  let total = 0
  for (const s of sessions) {
    if (!s.spend || s.lastActivityAtMs < midnight) continue
    if (s.spend.todayUsd == null) return undefined
    total += s.spend.todayUsd
  }
  return total
}

// turnCost is what one turn's model calls cost. A turn that started subtasks has none:
// their calls are on their own logs, so the sum here would fall short.
export function turnCost(log: LogState, turn: number): number | undefined {
  let total = 0
  for (const row of log.rows) {
    if (row.turn !== turn) continue
    const { item } = row
    if (isKind(item, 'child_session')) return undefined
    if (!isKind(item, 'usage')) continue
    if (!item.cost) return undefined
    total += item.cost.amount
  }
  return total
}
