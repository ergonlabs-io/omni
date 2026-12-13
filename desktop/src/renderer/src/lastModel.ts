import type { LogState } from '@ergonlabs/omni-client'

type Used = { model?: string; outputTokens?: number | null }

// lastModel is the model the last turn ran on, from what it was charged. Session.model is
// what the session was made with, which can be nothing, or a default that has since
// changed. A turn can charge more than one: the session's own where it's among them,
// and otherwise the one that wrote the most.
export function lastModel(log: LogState, made: string | null | undefined): string | undefined {
  for (let i = log.rows.length - 1; i >= 0; i--) {
    const item = log.rows[i]?.item
    if (item?.kind !== 'usage') continue
    const used = ((item.models ?? []) as Used[]).filter((m) => m.model)
    if (used.length === 0) continue
    if (used.some((m) => m.model === made)) return made ?? undefined
    return used.reduce((a, b) => ((b.outputTokens ?? 0) > (a.outputTokens ?? 0) ? b : a)).model
  }
  return made || undefined
}
