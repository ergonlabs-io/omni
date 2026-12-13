// Where a search result is in a transcript. The daemon names the entry it matched;
// this finds the row that shows it, which isn't always a row of its own.
import { type Display, isKind, type Item, type LogState } from '@ergonlabs/omni-client'

// The entry a session was opened at.
export type Target = { itemId: string; seq?: number | undefined }

// searchWords are the words of a query the daemon looks for: it leaves out a lone
// letter or sign, which is in nearly every entry.
export const searchWords = (query: string): string[] => query.toLowerCase().split(/\s+/).filter((w) => w.length > 1 || w.charCodeAt(0) > 127)

// FAR is how many entries further back than what is loaded a match may be and
// still be loaded without asking. Everything in between is loaded and drawn, which
// past this takes long enough that the person should choose it.
export const FAR = 3000

// behind is how many entries back from what is loaded a target is.
export const behind = (windowStart: number, target: Target | undefined): number =>
  target?.seq !== undefined && windowStart > target.seq ? windowStart - target.seq : 0

// loadsBack says to load what lies between: always when it is near, and when it is
// far only once asked.
export const loadsBack = (short: number, asked: boolean): boolean => short > 0 && (short <= FAR || asked)

// Some rows of the list draw nothing: a tool's diff is on its call's row, and
// the plan and the usage are shown elsewhere.
const drawn = (item: Item): boolean => !isKind(item, 'todo') && !isKind(item, 'usage') && !(isKind(item, 'diff') && !!item.toolCallId)

// found is the row to show for a target: its place in the transcript and the id of
// the item whose row it is. Nothing is found until the entry is loaded.
export function found(rows: Display[], log: LogState, target: Target): { at: number; item: string } | undefined {
  if (target.seq !== undefined && log.windowStart > target.seq) return undefined
  const entry = log.rows.find((r) => r.item.id === target.itemId)
  if (!entry) return undefined
  // A tool's diff is shown on its call's row.
  const diffOf = isKind(entry.item, 'diff') ? entry.item.toolCallId : undefined
  const call = diffOf ? log.rows.find((r) => isKind(r.item, 'tool_call') && r.item.toolCallId === diffOf) : undefined
  const wanted = call ?? entry
  const at = rows.findIndex((d) => (d.type === 'row' ? [d.row] : d.rows).some((r) => r.item.id === wanted.item.id))
  if (at >= 0) return { at, item: wanted.item.id }
  // A kind the transcript doesn't draw: the row drawn just before it.
  let near = -1
  rows.forEach((d, i) => {
    const first = d.type === 'row' ? d.row : d.rows[0]
    if (first && drawn(first.item) && first.firstSeen <= wanted.firstSeen) near = i
  })
  const row = rows[near]
  if (!row) return undefined
  const item = row.type === 'row' ? row.row.item.id : row.rows[0]!.item.id
  return { at: near, item }
}
