// Turns a session's entries and deltas into what the transcript shows. It is pure,
// so the desktop and phone apps share it.
//
// A session's log is the state, so this holds nothing that isn't derived from the
// log, and it never decides anything the daemon decides.
import type { ApprovalDecision, Session } from '../generated.js'
import { type Delta, type Entry, type Item, isKind } from '../items.js'

export type Row = {
  item: Item
  seq: number // the latest entry for this item
  firstSeen: number // where it sits, which an update never changes
  emittedAtMs: number
  turn: number // a seq range bounded by turn notices, because many items have no turnId
  startedEarlier: boolean // it began before the window this store loaded
}

export type Provisional = { itemId: string; field: string; text: string; attempt?: number | undefined }

export type LogState = {
  cursor: number // the last seq applied, so a resubscribe starts at cursor + 1
  windowStart: number
  rows: Row[]
  index: Map<string, number> // item id to its place in rows
  provisional: Provisional[]
  deadDeltas: Set<string> // items whose streaming has ended
  turnOpen: boolean
  turn: number
  turnBase: number // turn at windowStart, which loading earlier entries lowers
  decisions: Map<string, ApprovalDecision> // first decision per approval, as the daemon rules
}

const TURN_END = new Set(['turn_completed', 'turn_interrupted', 'turn_failed'])

// initial starts a store from a subscribe snapshot. Entries begin at windowStart,
// which may be mid-turn, so whether a turn is open comes from the session's state.
export function initial(session: Pick<Session, 'state'>, windowStart = 0): LogState {
  return {
    cursor: Math.max(windowStart - 1, 0),
    windowStart,
    rows: [],
    index: new Map(),
    provisional: [],
    deadDeltas: new Set(),
    turnOpen: ['running', 'waiting_for_capacity', 'requires_action'].includes(session.state),
    turn: 0,
    turnBase: 0,
    decisions: new Map(),
  }
}

export function applyEntry(s: LogState, e: Entry): LogState {
  if (e.seq <= s.cursor) return s // a replay after a reconnect
  const next: LogState = {
    ...s,
    cursor: e.seq,
    rows: s.rows,
    index: s.index,
    provisional: s.provisional,
    deadDeltas: s.deadDeltas,
    decisions: s.decisions,
  }
  const { item } = e

  if (isKind(item, 'notice')) {
    if (item.code === 'turn_started') {
      next.turnOpen = true
      next.turn = s.turn + 1
    } else if (TURN_END.has(item.code)) {
      next.turnOpen = false
      if (s.provisional.length > 0) {
        next.deadDeltas = new Set([...s.deadDeltas, ...s.provisional.map((p) => p.itemId)])
        next.provisional = []
      }
    }
  }
  if (isKind(item, 'approval_decision') && !s.decisions.has(item.approvalId)) {
    next.decisions = new Map(s.decisions).set(item.approvalId, item)
  }

  const at = s.index.get(item.id)
  if (at === undefined) {
    const row: Row = {
      item,
      seq: e.seq,
      firstSeen: e.seq,
      emittedAtMs: e.emittedAtMs,
      turn: next.turn,
      startedEarlier: s.windowStart > 0 && isKind(item, 'tool_call') && item.status !== 'pending',
    }
    next.rows = [...s.rows, row]
    next.index = new Map(s.index).set(item.id, s.rows.length)
  } else {
    const rows = s.rows.slice()
    const row = rows[at] as Row
    rows[at] = { ...row, item, seq: e.seq }
    next.rows = rows
  }

  if (s.provisional.some((p) => p.itemId === item.id)) {
    next.provisional = next.provisional.filter((p) => p.itemId !== item.id)
    next.deadDeltas = new Set([...next.deadDeltas, item.id])
  }
  return next
}

// prepend puts the entries from..windowStart-1 in front of what is loaded, as if the
// store had begun at from. What is loaded keeps its rows, so a view holding them keeps
// its place. An item that began in the new range moves up to where it began, since
// that is where it sits, and turns are numbered back from the first loaded one.
export function prepend(s: LogState, from: number, entries: Entry[]): LogState {
  if (from >= s.windowStart) return s
  const batch = entries.filter((e) => e.seq >= from && e.seq < s.windowStart)
  const turns = batch.filter((e) => isKind(e.item, 'notice') && e.item.code === 'turn_started').length
  const turnBase = s.turnBase - turns
  const rows: Row[] = []
  const at = new Map<string, number>()
  const moved = new Map<string, Row>()
  const decisions = new Map<string, ApprovalDecision>()
  let turn = turnBase
  for (const e of batch) {
    const { item } = e
    if (isKind(item, 'notice') && item.code === 'turn_started') turn++
    if (isKind(item, 'approval_decision') && !decisions.has(item.approvalId)) decisions.set(item.approvalId, item)
    const began = from > 1 && isKind(item, 'tool_call') && item.status !== 'pending'
    const here = at.get(item.id)
    if (here !== undefined) {
      if (moved.has(item.id)) continue
      rows[here] = { ...(rows[here] as Row), item, seq: e.seq }
      continue
    }
    const later = s.rows[s.index.get(item.id) ?? -1]
    at.set(item.id, rows.length)
    // The loaded row has the item's latest state, and this entry is where it began.
    rows.push(later ? { ...later, firstSeen: e.seq, emittedAtMs: e.emittedAtMs, turn, startedEarlier: began } : { item, seq: e.seq, firstSeen: e.seq, emittedAtMs: e.emittedAtMs, turn, startedEarlier: began })
    if (later) moved.set(item.id, later)
  }
  const kept = moved.size ? s.rows.filter((r) => !moved.has(r.item.id)) : s.rows
  const all = [...rows, ...kept]
  const index = new Map<string, number>()
  all.forEach((r, i) => index.set(r.item.id, i))
  for (const [id, d] of s.decisions) if (!decisions.has(id)) decisions.set(id, d)
  return { ...s, windowStart: from > 1 ? from : 0, turnBase, rows: all, index, decisions }
}

// applyDelta shows text that has no entry yet. The entry for a streaming message
// is only written when the response ends, so a delta with no item is the normal
// case. Deltas take a separate channel and can land after the final entry.
export function applyDelta(s: LogState, d: Delta): LogState {
  if (s.index.has(d.itemId) || s.deadDeltas.has(d.itemId) || !s.turnOpen) return s
  const i = s.provisional.findIndex((p) => p.itemId === d.itemId && p.field === d.field)
  const provisional = s.provisional.slice()
  const p = provisional[i]
  // A retry starts the response again, so its first delta replaces the last try's.
  const text = p && p.attempt === d.attempt ? p.text + d.text : d.text
  const next: Provisional = { itemId: d.itemId, field: d.field, text, attempt: d.attempt }
  if (i < 0) provisional.push(next)
  else provisional[i] = next
  return { ...s, provisional }
}

export const replay = (s: LogState, entries: Entry[]): LogState => entries.reduce(applyEntry, s)

export type TranscriptView = 'normal' | 'thinking' | 'verbose'

const QUIET_NOTICES = new Set([
  'turn_started',
  'turn_completed',
  'session_interrupt',
  'session_cancelled',
  'session_resumed',
  'turn_retried', // the turn that follows shows what came of it
  'compaction_requested',
  'model_retry', // the live strip shows it
  'real_credentials_allowed', // the person set it in omni.conf; the log keeps the record
])

const HIDDEN_KINDS = new Set(['model_call', 'context_prefix', 'model_output', 'todo', 'approval_decision'])

function visible(row: Row, view: TranscriptView): boolean {
  if (view === 'verbose') return true
  if (HIDDEN_KINDS.has(row.item.kind)) return false
  if (isKind(row.item, 'notice')) return !QUIET_NOTICES.has(row.item.code)
  if (isKind(row.item, 'user_message')) return row.item.source !== 'system' // context the loop adds
  return true
}

// footers moves a turn's usage to its end. The log has one for each model call, and
// the last one, once the turn is over, is the only one a person reads.
function footers(s: LogState, rows: Row[]): Row[] {
  const out: Row[] = []
  let usage: Row | undefined
  rows.forEach((row, i) => {
    // A message comes before its turn's start, so it's the end of the last one.
    if (usage && row.item.kind === 'user_message') {
      out.push(usage)
      usage = undefined
    }
    if (row.item.kind === 'usage') usage = row
    else out.push(row)
    const ended = rows[i + 1] ? rows[i + 1]?.turn !== row.turn : !s.turnOpen
    if (ended && usage) {
      out.push(usage)
      usage = undefined
    }
  })
  return out
}

export type Display =
  | { type: 'row'; row: Row }
  | { type: 'activity'; rows: Row[]; label: string }

const GROUPABLE = new Set(['read', 'search', 'think'])
const MIN_GROUP = 3
const MIN_FAILED = 2

function finishedQuietTool(row: Row): boolean {
  return isKind(row.item, 'tool_call') && row.item.status === 'completed' && GROUPABLE.has(row.item.toolKind)
}

// A send that failed says why on its own row, so it is never folded.
function failedTool(row: Row): boolean {
  return isKind(row.item, 'tool_call') && row.item.status === 'failed' && row.item.tool !== 'message'
}

function label(rows: Row[]): string {
  const counts = new Map<string, number>()
  for (const r of rows) {
    if (isKind(r.item, 'tool_call')) counts.set(r.item.toolKind, (counts.get(r.item.toolKind) ?? 0) + 1)
  }
  const part = (kind: string, one: string, many: string) => {
    const n = counts.get(kind)
    if (!n) return ''
    return n === 1 ? one : many.replace('#', String(n))
  }
  const parts = [
    part('read', 'Read 1 file', 'Read # files'),
    part('search', 'searched once', 'searched # times'),
    part('think', 'thought once', 'thought # times'),
  ].filter(Boolean)
  return parts.join(', ')
}

// display is the transcript in order. Runs of finished quiet tools collapse, and so
// do runs of steps that failed, into one line that opens. A step that finished and
// changed something is never inside a group.
export function display(s: LogState, view: TranscriptView = 'normal'): Display[] {
  const shown = s.rows.filter((r) => visible(r, view))
  if (view === 'verbose') return shown.map((row) => ({ type: 'row', row }))
  const rows = footers(s, shown)
  const out: Display[] = []
  let run: Row[] = []
  let failing = false // what the run is of
  const flush = () => {
    if (run.length >= (failing ? MIN_FAILED : MIN_GROUP)) {
      out.push({ type: 'activity', rows: run, label: failing ? `${run.length} steps didn’t work` : label(run) })
    } else out.push(...run.map((row): Display => ({ type: 'row', row })))
    run = []
  }
  for (const row of rows) {
    const failed = failedTool(row)
    if (failed || finishedQuietTool(row)) {
      if (failed !== failing) flush()
      failing = failed
      run.push(row)
    } else {
      flush()
      out.push({ type: 'row', row })
    }
  }
  flush()
  return out
}

// from is where a moved file was, or what a copy was made from; path is where it is
// now. binary says the file isn't text, so there are no lines to draw. putBack says a
// put back since has taken it back to how it was before the turn that changed it.
export type ChangedFile = {
  path: string
  change: string
  added: number
  removed: number
  patch?: string | null
  from?: string
  binary?: boolean
  putBack?: boolean
}

// putBacks is the files a put back has taken back to before a turn, and not changed
// since: by path, the turn (as Row.turn counts them) they are back to before. A put
// back that names no turn, such as one undone, leaves its files as changed again.
export function putBacks(s: LogState): Map<string, number> {
  const back = new Map<string, number>()
  const turnOf = new Map<string, number>()
  for (const row of s.rows) {
    const { item } = row
    if (isKind(item, 'diff')) {
      if (item.id.startsWith('diff:')) turnOf.set(item.id.slice('diff:'.length), row.turn)
      // A turn's own diff at its end restates what its tools did; a change after the
      // put back is a tool's.
      if (item.toolCallId) {
        for (const c of item.changes ?? []) {
          back.delete(c.path)
          if (c.from) back.delete(c.from)
        }
      }
      continue
    }
    if (!isKind(item, 'notice') || item.code !== 'checkpoint_reverted' || !item.putBack) continue
    const turn = item.putBack.turn ? turnOf.get(item.putBack.turn) : undefined
    for (const path of item.putBack.paths ?? []) {
      if (turn === undefined) back.delete(path)
      else back.set(path, Math.min(back.get(path) ?? turn, turn))
    }
  }
  return back
}

// changes is the loaded range's files, latest diff per path, each marked if a put back
// has taken it back since.
export function changes(s: LogState): ChangedFile[] {
  const files = new Map<string, ChangedFile>()
  for (const { item } of s.rows) {
    if (!isKind(item, 'diff')) continue
    for (const c of item.changes ?? []) {
      // A moved file is no longer where an earlier diff left it.
      if (c.change === 'move' && c.from) files.delete(c.from)
      files.set(c.path, {
        path: c.path,
        change: c.change,
        added: c.added ?? 0,
        removed: c.removed ?? 0,
        patch: c.patch,
        ...(c.from ? { from: c.from } : {}),
        ...(c.binary ? { binary: true } : {}),
      })
    }
  }
  const back = putBacks(s)
  return [...files.values()].map((f) => (back.has(f.path) ? { ...f, putBack: true } : f))
}

// unfinished says a tool row can't still be working: no turn is open to run it.
export const unfinished = (s: LogState, status: string): boolean =>
  !s.turnOpen && (status === 'pending' || status === 'in_progress')

// liveTool is the latest tool in progress, for the live strip.
export function liveTool(s: LogState): string | undefined {
  for (let i = s.rows.length - 1; i >= 0; i--) {
    const { item } = s.rows[i] as Row
    if (isKind(item, 'tool_call') && item.status === 'in_progress') return item.title
  }
  return undefined
}
