import { describe, expect, it } from 'vitest'
import type { Entry, Item } from '../items.js'
import { applyDelta, applyEntry, changes, display, initial, liveTool, prepend, putBacks, replay, unfinished } from './reducer.js'

let at = 0
const entry = (seq: number, item: Item, turnId?: string): Entry => ({
  seq,
  sessionId: 's',
  epoch: 1,
  emittedAtMs: ++at,
  turnId,
  item,
})
const notice = (id: string, code: string): Item => ({ id, kind: 'notice', level: 'info', code, text: code })
const tool = (id: string, status: string, toolKind = 'read'): Item => ({
  id,
  kind: 'tool_call',
  toolCallId: id,
  tool: toolKind,
  toolKind,
  title: `${toolKind} ${id}`,
  status,
})
const text = (id: string, t: string): Item => ({ id, kind: 'assistant_message', content: [{ type: 'text', text: t }] })
const idle = { state: 'idle' }
const running = { state: 'running' }

describe('entries', () => {
  it('keeps an updated item where it first appeared, with the latest content', () => {
    const s = replay(initial(idle), [
      entry(1, tool('a', 'pending')),
      entry(2, text('m', 'hello')),
      entry(3, tool('a', 'completed')),
    ])
    expect(s.rows.map((r) => r.item.id)).toEqual(['a', 'm'])
    expect((s.rows[0]?.item as { status: string }).status).toBe('completed')
    expect(s.rows[0]?.seq).toBe(3)
    expect(s.rows[0]?.firstSeen).toBe(1)
  })

  it('ignores anything at or below the cursor, so a replay changes nothing', () => {
    const s = replay(initial(idle), [entry(1, text('m', 'one')), entry(2, text('m', 'two'))])
    expect(applyEntry(s, entry(1, text('m', 'one')))).toBe(s)
    expect(applyEntry(s, entry(2, text('m', 'two')))).toBe(s)
  })

  it('takes the first decision for an approval, across different item ids', () => {
    const decide = (id: string, by: string): Item => ({
      id,
      kind: 'approval_decision',
      approvalId: 'apr',
      decision: 'allow_once',
      by,
      isAutomatic: false,
    })
    const s = replay(initial(idle), [entry(1, decide('client', 'you')), entry(2, decide('tool-copy', 'tool'))])
    expect(s.decisions.get('apr')?.by).toBe('you')
    expect(s.decisions.size).toBe(1)
  })

  it('counts turns from notices, so items with no turnId still land in one', () => {
    const s = replay(initial(idle), [
      entry(1, notice('n1', 'turn_started')),
      entry(2, text('m', 'hi'), 't1'),
      entry(3, { id: 'd', kind: 'approval_decision', approvalId: 'x', decision: 'r', by: 'y', isAutomatic: false }),
      entry(4, notice('n2', 'turn_completed')),
      entry(5, notice('n3', 'turn_started')),
      entry(6, text('m2', 'again'), 't2'),
    ])
    expect(s.rows.find((r) => r.item.id === 'd')?.turn).toBe(1)
    expect(s.rows.find((r) => r.item.id === 'm2')?.turn).toBe(2)
  })
})

describe('deltas', () => {
  const open = applyEntry(initial(idle), entry(1, notice('n', 'turn_started')))
  const delta = (itemId: string, t: string, field = 'text') => ({ sessionId: 's', itemId, field, text: t })

  it('streams into a provisional row before any entry exists', () => {
    const s = applyDelta(applyDelta(open, delta('m', 'Add')), delta('m', 'ing'))
    expect(s.provisional).toEqual([{ itemId: 'm', field: 'text', text: 'Adding' }])
    expect(s.rows).toHaveLength(1) // the notice
  })

  it('keeps text and reasoning for one item apart', () => {
    const s = applyDelta(applyDelta(open, delta('m', 'think', 'reasoning')), delta('m', 'say'))
    expect(s.provisional).toHaveLength(2)
  })

  it('starts again when a retried call does', () => {
    const attempt = (t: string, n: number) => ({ ...delta('m', t), attempt: n })
    const s = applyDelta(applyDelta(applyDelta(open, attempt('Hel', 1)), attempt('lo', 1)), attempt('Hi', 2))
    expect(s.provisional.map((p) => p.text)).toEqual(['Hi'])
  })

  it('lets the entry replace the preview, and ignores a late delta', () => {
    let s = applyDelta(open, delta('m', 'Add'))
    s = applyEntry(s, entry(2, text('m', 'Adding a 422')))
    expect(s.provisional).toEqual([])
    expect(applyDelta(s, delta('m', ' late'))).toBe(s)
  })

  it('clears what is left when the turn ends, including a reasoning delta with no matching entry', () => {
    let s = applyDelta(open, delta('m', 'orphan', 'reasoning'))
    s = applyEntry(s, entry(2, notice('e', 'turn_interrupted')))
    expect(s.provisional).toEqual([])
    expect(applyDelta(s, delta('m', 'late', 'reasoning'))).toBe(s)
  })

  it('accepts deltas when the window starts mid-turn, with no turn_started seen', () => {
    const s = applyDelta(initial(running, 400), delta('m', 'mid'))
    expect(s.provisional).toHaveLength(1)
  })

  it('refuses deltas when no turn is open', () => {
    const s = initial(idle)
    expect(applyDelta(s, delta('m', 'x'))).toBe(s)
  })
})

describe('windows', () => {
  it('starts its cursor just below the window', () => {
    const s = initial(running, 400)
    expect(s.cursor).toBe(399)
    expect(applyEntry(s, entry(400, text('m', 'x'))).cursor).toBe(400)
  })

  it('marks a tool that began before the window, and sits it where it was first seen', () => {
    const s = replay(initial(running, 400), [entry(400, text('m', 'x')), entry(401, tool('old', 'completed'))])
    expect(s.rows.map((r) => r.item.id)).toEqual(['m', 'old'])
    expect(s.rows[1]?.startedEarlier).toBe(true)
  })

  it('does not mark a tool that began inside the window', () => {
    const s = replay(initial(running, 400), [entry(400, tool('new', 'pending'))])
    expect(s.rows[0]?.startedEarlier).toBe(false)
  })
})

describe('display', () => {
  it('collapses three or more finished quiet tools', () => {
    const s = replay(initial(idle), [
      entry(1, tool('a', 'completed')),
      entry(2, tool('b', 'completed')),
      entry(3, tool('c', 'completed', 'search')),
    ])
    expect(display(s)).toEqual([expect.objectContaining({ type: 'activity', label: 'Read 2 files, searched once' })])
  })

  it('leaves two alone', () => {
    const s = replay(initial(idle), [entry(1, tool('a', 'completed')), entry(2, tool('b', 'completed'))])
    expect(display(s).map((d) => d.type)).toEqual(['row', 'row'])
  })

  it('folds a run of failed steps into one line, apart from the quiet ones', () => {
    const s = replay(initial(idle), [
      entry(1, tool('a', 'completed')),
      entry(2, tool('b', 'completed')),
      entry(3, tool('c', 'completed')),
      entry(4, tool('f', 'failed', 'execute')),
      entry(5, tool('g', 'failed', 'execute')),
      entry(6, tool('e', 'completed', 'edit')),
      entry(7, tool('h', 'failed', 'execute')),
    ])
    expect(display(s).map((d) => (d.type === 'activity' ? d.label : d.row.item.id))).toEqual(['Read 3 files', '2 steps didn’t work', 'e', 'h'])
  })

  it('never hides an edit, a lone failure or a call still pending', () => {
    const s = replay(initial(running), [
      entry(1, tool('a', 'completed')),
      entry(2, tool('b', 'completed')),
      entry(3, tool('e', 'completed', 'edit')),
      entry(4, tool('c', 'completed')),
      entry(5, tool('f', 'failed')),
      entry(6, tool('d', 'completed')),
      entry(7, tool('p', 'pending', 'other')),
    ])
    expect(display(s).every((d) => d.type === 'row')).toBe(true)
  })

  it('hides plumbing in normal and shows everything in verbose', () => {
    const s = replay(initial(idle), [
      entry(1, notice('n', 'turn_started')),
      entry(2, { id: 'p', kind: 'context_prefix' }),
      entry(3, notice('f', 'turn_failed')),
    ])
    expect(display(s).map((d) => d.type === 'row' && d.row.item.id)).toEqual(['f'])
    expect(display(s, 'verbose')).toHaveLength(3)
  })

  it('keeps an unknown kind, as a generic row', () => {
    const s = replay(initial(idle), [entry(1, { id: 'x', kind: 'vendor:shiny', anything: 1 })])
    expect(display(s)).toHaveLength(1)
  })

  it('shows an unknown notice code', () => {
    const s = replay(initial(idle), [entry(1, notice('n', 'brand_new_code'))])
    expect(display(s)).toHaveLength(1)
  })
})

describe('selectors', () => {
  it('reports the latest diff per path', () => {
    const diff = (id: string, added: number): Item => ({
      id,
      kind: 'diff',
      toolCallId: id,
      changes: [{ path: 'a.go', change: 'modify', added, removed: 1 }],
    })
    expect(changes(replay(initial(idle), [entry(1, diff('d1', 5)), entry(2, diff('d2', 9))]))).toEqual([
      expect.objectContaining({ path: 'a.go', added: 9 }),
    ])
  })

  it('shows a moved file once, at its new place', () => {
    const modify: Item = { id: 'd1', kind: 'diff', toolCallId: 'd1', changes: [{ path: 'a.txt', change: 'modify', added: 1, removed: 1 }] }
    const move: Item = { id: 'd2', kind: 'diff', toolCallId: 'd2', changes: [{ path: 'Docs/a.txt', change: 'move', from: 'a.txt' }] }
    expect(changes(replay(initial(idle), [entry(1, modify), entry(2, move)]))).toEqual([expect.objectContaining({ path: 'Docs/a.txt', change: 'move', from: 'a.txt' })])
  })

  it('marks what a put back took back, until it is undone or changed again', () => {
    const turnDiff: Item = { id: 'diff:t1', kind: 'diff', changes: [{ path: 'a.txt', change: 'delete' }, { path: 'Photos/b.jpg', change: 'move', from: 'b.jpg' }, { path: 'c.txt', change: 'modify' }] }
    const back = (id: string, turn: string | undefined, paths: string[]): Item =>
      ({ id, kind: 'notice', level: 'info', code: 'checkpoint_reverted', text: 'You put back', putBack: { turn, paths } }) as Item
    const marked = (s: ReturnType<typeof replay>) => changes(s).filter((f) => f.putBack).map((f) => f.path).sort()
    let s = replay(initial(idle), [entry(1, turnDiff), entry(2, back('n1', 't1', ['a.txt', 'Photos/b.jpg', 'b.jpg']))])
    expect(marked(s)).toEqual(['Photos/b.jpg', 'a.txt'])
    expect(putBacks(s).has('c.txt')).toBe(false)
    // Changed again by a tool, it counts as changed.
    const again: Item = { id: 'd9', kind: 'diff', toolCallId: 'd9', changes: [{ path: 'a.txt', change: 'add' }] }
    expect(marked(replay(s, [entry(3, again)]))).toEqual(['Photos/b.jpg'])
    // Undone, the put back names no turn, and the files are changed again.
    s = replay(s, [entry(3, back('n2', undefined, ['a.txt', 'Photos/b.jpg', 'b.jpg']))])
    expect(marked(s)).toEqual([])
  })

  it('calls a tool unfinished only when no turn could be running it', () => {
    expect(unfinished(initial(idle), 'in_progress')).toBe(true)
    expect(unfinished(initial(running), 'in_progress')).toBe(false)
    expect(unfinished(initial(idle), 'completed')).toBe(false)
  })

  it('finds the tool in progress', () => {
    const s = replay(initial(running), [entry(1, tool('a', 'completed')), entry(2, tool('b', 'in_progress'))])
    expect(liveTool(s)).toBe('read b')
  })
})

describe('what a person reads', () => {
  const entry = (seq: number, item: Item): Entry => ({ seq, sessionId: 's', epoch: 1, emittedAtMs: seq, item })
  const note = (id: string, code: string): Item => ({ id, kind: 'notice', level: 'info', code, text: code })
  const usage = (id: string): Item => ({ id, kind: 'usage', context: { used: 1 } }) as Item
  const say = (id: string): Item => ({ id, kind: 'assistant_message', content: [{ type: 'text', text: 'x' }] }) as Item
  const ids = (s: ReturnType<typeof replay>, view: 'normal' | 'verbose' = 'normal') =>
    display(s, view).flatMap((d) => (d.type === 'row' ? [d.row.item.id] : []))

  it('shows one usage row, at the end of a finished turn', () => {
    const items = [note('a', 'turn_started'), usage('u1'), say('m1'), usage('u2'), say('m2'), note('b', 'turn_completed')]
    const s = replay(initial({ state: 'idle' }), items.map((it, i) => entry(i + 1, it)))
    expect(ids(s)).toEqual(['m1', 'm2', 'u2'])
    expect(ids(s, 'verbose')).toContain('u1')
  })

  it('leaves the credentials override to the log', () => {
    const s = replay(initial({ state: 'idle' }), [entry(1, note('r', 'real_credentials_allowed')), entry(2, say('m'))])
    expect(ids(s)).toEqual(['m'])
    expect(ids(s, 'verbose')).toEqual(['r', 'm'])
  })

  it('keeps a usage row ahead of the next message', () => {
    const you = { id: 'y', kind: 'user_message', source: 'human', content: [] } as Item
    const items = [note('a', 'turn_started'), usage('u1'), say('m1'), note('b', 'turn_completed'), you, note('c', 'turn_started')]
    const s = replay(initial({ state: 'running' }), items.map((it, i) => entry(i + 1, it)))
    expect(ids(s)).toEqual(['m1', 'u1', 'y'])
  })

  it('holds the usage row back while the turn is open', () => {
    const items = [note('a', 'turn_started'), usage('u1'), say('m1')]
    const s = replay(initial({ state: 'running' }), items.map((it, i) => entry(i + 1, it)))
    expect(ids(s)).toEqual(['m1'])
  })

  it('keeps the context the loop adds out of the transcript', () => {
    const context = { id: 'c', kind: 'user_message', source: 'system', content: [{ type: 'text', text: 'Date' }] } as Item
    const s = replay(initial({ state: 'idle' }), [entry(1, context)])
    expect(ids(s)).toEqual([])
    expect(ids(s, 'verbose')).toEqual(['c'])
  })
})

describe('initial', () => {
  it('treats a session queued for capacity as inside a turn', () => {
    expect(initial({ ...idle, state: 'waiting_for_capacity' }).turnOpen).toBe(true)
  })
})

describe('prepend', () => {
  const decide = (id: string, approvalId: string, by: string): Item => ({
    id,
    kind: 'approval_decision',
    approvalId,
    decision: 'approved',
    decidedBy: by,
  }) as unknown as Item
  const log: Entry[] = [
    entry(1, notice('t1', 'turn_started')),
    entry(2, tool('a', 'pending')),
    entry(3, tool('b', 'pending')),
    entry(4, decide('d1', 'ap1', 'first')),
    entry(5, notice('t1e', 'turn_completed')),
    entry(6, notice('t2', 'turn_started')),
    entry(7, tool('a', 'in_progress')),
    entry(8, text('m', 'hello')),
    entry(9, decide('d2', 'ap1', 'second')),
    entry(10, tool('a', 'completed')),
    entry(11, notice('t2e', 'turn_completed')),
  ]
  const shape = (s: ReturnType<typeof initial>) => ({
    ids: s.rows.map((r) => r.item.id),
    items: s.rows.map((r) => r.item),
    seqs: s.rows.map((r) => [r.seq, r.firstSeen, r.emittedAtMs]),
    turns: s.rows.map((r) => r.turn - s.turnBase),
    index: [...s.index],
    earlier: s.rows.map((r) => r.startedEarlier),
    decided: [...s.decisions].map(([k, d]) => [k, (d as unknown as { decidedBy: string }).decidedBy]),
    windowStart: s.windowStart,
    cursor: s.cursor,
  })
  const from = (start: number) => replay(initial(idle, start), log.filter((e) => e.seq >= start))

  it('gives what reading from the start would, wherever the window began', () => {
    const whole = shape(from(0))
    for (const start of [2, 4, 5, 6, 7, 10]) {
      expect(shape(prepend(from(start), 0, log.filter((e) => e.seq < start))), `window at ${start}`).toEqual(whole)
    }
  })

  it('gives the same in several steps, oldest last', () => {
    const whole = shape(from(0))
    let s = from(9)
    s = prepend(s, 6, log.filter((e) => e.seq >= 6 && e.seq < 9))
    s = prepend(s, 3, log.filter((e) => e.seq >= 3 && e.seq < 6))
    s = prepend(s, 1, log.filter((e) => e.seq < 3))
    expect(shape(s)).toEqual(whole)
  })

  it('moves an item that began earlier up to where it began', () => {
    const s = prepend(from(7), 2, log.filter((e) => e.seq >= 2 && e.seq < 7))
    expect(s.rows.map((r) => r.item.id).slice(0, 3)).toEqual(['a', 'b', 'd1'])
    expect((s.rows[0]?.item as { status: string }).status).toBe('completed')
    expect(s.rows[0]?.firstSeen).toBe(2)
    expect(s.rows[0]?.startedEarlier).toBe(false)
  })

  it('keeps the rows it was given, so nothing loaded redraws', () => {
    const base = from(6)
    const next = prepend(base, 1, log.filter((e) => e.seq < 6))
    const kept = base.rows.filter((r) => r.item.id !== 'a')
    for (const r of kept) expect(next.rows).toContain(r)
  })

  it('leaves a store that has everything alone, and says so at the start', () => {
    const base = from(0)
    expect(prepend(base, 0, [])).toBe(base)
    expect(from(1).windowStart).toBe(1)
    expect(prepend(from(5), 1, log.filter((e) => e.seq < 5)).windowStart).toBe(0)
  })

  it('goes on taking live entries afterwards', () => {
    const s = applyEntry(prepend(from(6), 1, log.filter((e) => e.seq < 6)), entry(12, text('n', 'more')))
    expect(s.rows.at(-1)?.item.id).toBe('n')
    expect(s.index.get('n')).toBe(s.rows.length - 1)
  })
})
