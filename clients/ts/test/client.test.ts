import { describe, expect, it, vi } from 'vitest'
import { ClosedError, OmniClient, RpcError, TimeoutError } from '../src/client.js'
import { follow } from '../src/follow.js'
import { followRoster, type Roster } from '../src/roster.js'
import type { Transport } from '../src/transport.js'

type Sent = { id: number; method: string; params: Record<string, unknown> }

// A daemon in the test's hands: it answers hello, then does what the test says.
function fake() {
  const sent: Sent[] = []
  const t: Transport & { sent: Sent[]; push: (m: unknown) => void; answer: (r: unknown) => void } = {
    sent,
    onFrame: undefined,
    onClose: undefined,
    close: () => t.onClose?.(),
    send(frame) {
      const m = JSON.parse(frame) as Sent
      sent.push(m)
      if (m.method === 'daemon.hello') {
        queueMicrotask(() => t.push({ id: m.id, result: { protocol: 0, grants: ['*'] } }))
      }
    },
    push: (m) => t.onFrame?.(JSON.stringify({ jsonrpc: '2.0', ...(m as object) })),
    answer: (result) => t.push({ id: sent.at(-1)?.id, result }),
  }
  return t
}

const connect = (t: Transport) => OmniClient.connect(t, { client: { name: 't', version: '0' } })
const tick = () => new Promise((r) => setTimeout(r))
const snapshot = (id: string, headSeq: number) => ({
  subscriptionId: id,
  session: { id: 's', state: 'idle' },
  pendingApprovals: null,
  todo: null,
  tasks: null,
  headSeq,
  writerEpoch: 1,
})
const entry = (seq: number) => ({
  seq,
  emittedAtMs: 1,
  item: { kind: 'notice', id: `i${seq}`, level: 'info', code: 'x', text: 'x' },
})

describe('OmniClient', () => {
  it('turns a refusal into an RpcError with its code', async () => {
    const t = fake()
    const c = await connect(t)
    const call = c.call('session.get', { sessionId: 'x' })
    t.push({ id: t.sent.at(-1)?.id, error: { code: -32000, message: 'no', data: { code: 'not_found' } } })
    const e = await call.catch((x: unknown) => x)
    expect(e).toBeInstanceOf(RpcError)
    expect((e as RpcError).code).toBe('not_found')
  })

  it('fails calls in flight when the connection closes, and later ones too', async () => {
    const t = fake()
    const c = await connect(t)
    const call = c.call('session.get', { sessionId: 'x' })
    t.onClose?.(new Error('gone'))
    await expect(call).rejects.toBeInstanceOf(ClosedError)
    await expect(c.call('session.get', { sessionId: 'x' })).rejects.toBeInstanceOf(ClosedError)
  })

  it('times out a daemon that says nothing', async () => {
    const c = await connect(fake())
    const failure = await c.call('session.get', { sessionId: 'x' }, { timeoutMs: 5 }).catch((x: unknown) => x)
    expect(failure).toBeInstanceOf(TimeoutError)
    expect(failure).not.toBeInstanceOf(ClosedError) // the connection is up
    expect((failure as Error).message).not.toMatch(/closed/)
  })

  it('gives back a subscription whose answer came after the timeout', async () => {
    vi.useFakeTimers()
    try {
      const t = fake()
      const c = await connect(t)
      const sub = c.subscribe({ sessionId: 's', from: 0 }, {})
      const late = sub.catch((x: unknown) => x)
      const id = t.sent.at(-1)?.id
      await vi.advanceTimersByTimeAsync(30_000)
      expect(await late).toBeInstanceOf(TimeoutError)
      t.push({ id, result: snapshot('late', 0) })
      const last = t.sent.at(-1)
      expect(last?.method).toBe('session.unsubscribe')
      expect(last?.params).toEqual({ subscriptionId: 'late' })
    } finally {
      vi.useRealTimers()
    }
  })

  it('ends the connection on a frame it cannot read or that has the wrong shape, and skips an unknown method', async () => {
    for (const frame of ['not json {', 'null', JSON.stringify({ method: 'session.entry' })]) {
      const t = fake()
      const c = await connect(t)
      let ended: Error | undefined
      c.onClose((e) => (ended = e))
      expect(() => t.onFrame?.(frame)).not.toThrow()
      expect(ended).toBeInstanceOf(ClosedError)
    }
    // A session.entry that names a subscription but carries no entry would break the reducer.
    const t = fake()
    const c = await connect(t)
    let ended = false
    c.onClose(() => (ended = true))
    const sub = c.subscribe({ sessionId: 's', from: 0 }, { onEntry: () => {} })
    t.answer(snapshot('a', 0))
    await sub
    expect(() => t.push({ method: 'session.entry', params: { subscriptionId: 'a' } })).not.toThrow()
    expect(ended).toBe(true)
    // An unknown method is skipped, and the connection lives.
    const u = fake()
    const d = await connect(u)
    let closed = false
    d.onClose(() => (closed = true))
    u.push({ method: 'daemon.somethingNew', params: { subscriptionId: 'x' } })
    u.push({ method: 'daemon.somethingNew' })
    expect(closed).toBe(false)
  })

  it('leaves the connection up when an app callback throws on an entry', async () => {
    const t = fake()
    const c = await connect(t)
    let closed = false
    c.onClose(() => (closed = true))
    const sub = c.subscribe({ sessionId: 's', from: 0 }, { onEntry: () => { throw new Error('render bug') } })
    t.answer(snapshot('a', 0))
    await sub
    expect(() => t.push({ method: 'session.entry', params: { subscriptionId: 'a', entry: entry(1) } })).toThrow('render bug')
    expect(closed).toBe(false)
  })

  it('removes the handlers and unsubscribes when the result handler throws', async () => {
    const t = fake()
    const c = await connect(t)
    const seen: number[] = []
    const sub = c.subscribe({ sessionId: 's', from: 0 }, { onEntry: (e) => seen.push(e.seq) }, () => {
      throw new Error('bad snapshot')
    })
    t.answer(snapshot('a', 0))
    await expect(sub).rejects.toThrow('bad snapshot')
    expect(t.sent.at(-1)?.method).toBe('session.unsubscribe')
    expect(t.sent.at(-1)?.params).toEqual({ subscriptionId: 'a' })
    t.push({ method: 'session.entry', params: { subscriptionId: 'a', entry: entry(1) } })
    expect(seen).toEqual([])
  })

  it('rejects a call whose result handler throws, instead of leaving it hanging', async () => {
    const t = fake()
    const c = await connect(t)
    const sub = c.subscribe({ sessionId: 's', from: 0 }, {}, () => {
      throw new Error('bad snapshot')
    })
    expect(() => t.answer(snapshot('a', 0))).not.toThrow()
    await expect(sub).rejects.toThrow('bad snapshot')
  })

  // A regression guard: request() also refuses calls on a closed client, so no single
  // revert of the close-time handling makes this fail.
  it('ignores a late answer that comes after the connection closed', async () => {
    vi.useFakeTimers()
    try {
      const t = fake()
      const c = await connect(t)
      const late = c.subscribe({ sessionId: 's', from: 0 }, {}).catch((x: unknown) => x)
      const id = t.sent.at(-1)?.id
      await vi.advanceTimersByTimeAsync(30_000)
      await late
      c.close()
      const sent = t.sent.length
      expect(() => t.push({ id, result: snapshot('late', 0) })).not.toThrow()
      expect(t.sent.length).toBe(sent) // nothing to give back to a daemon that is gone
    } finally {
      vi.useRealTimers()
    }
  })

  it('keeps no more than a bounded number of timed-out subscribes', async () => {
    vi.useFakeTimers()
    try {
      const t = fake()
      const c = await connect(t)
      const first = c.subscribe({ sessionId: 's', from: 0 }, {}).catch((x: unknown) => x)
      const idFirst = t.sent.at(-1)?.id
      for (let i = 0; i < 300; i++) c.subscribe({ sessionId: 's', from: 0 }, {}).catch(() => {})
      await vi.advanceTimersByTimeAsync(30_000)
      await first
      const sent = t.sent.length
      t.push({ id: idFirst, result: snapshot('old', 0) }) // the oldest was dropped to stay in bounds
      expect(t.sent.length).toBe(sent)
    } finally {
      vi.useRealTimers()
    }
  })

  it('misses no entry that lands right behind the subscribe result', async () => {
    const t = fake()
    const c = await connect(t)
    const seen: number[] = []
    const sub = c.subscribe({ sessionId: 's', from: 0 }, { onEntry: (e) => seen.push(e.seq) })
    // Two frames in one tick, with no chance for the awaiting caller to run between.
    t.answer(snapshot('sub', 3))
    t.push({ method: 'session.entry', params: { subscriptionId: 'sub', entry: entry(1) } })
    await sub
    expect(seen).toEqual([1])
  })

  it('hands a browser pane its state and frames, and stops after unwatch', async () => {
    const t = fake()
    const c = await connect(t)
    const states: string[] = []
    const frames: number[] = []
    const watching = c.browserWatch({ sessionId: 's', frames: true }, {
      onState: (s) => states.push(s.status),
      onFrame: (f) => frames.push(f.seq),
    })
    const state = { sessionId: 's', status: 'off', tabs: [], back: false, forward: false, takeover: 'none', headed: false, width: 0, height: 0, devServers: [] }
    t.answer({ subscriptionId: 'sub_1', state })
    const w = await watching
    t.push({ method: 'browser.state', params: { subscriptionId: 'sub_1', state: { ...state, status: 'open' } } })
    t.push({ method: 'browser.frame', params: { subscriptionId: 'sub_1', tab: 1, data: '/9j/', width: 1280, height: 800, seq: 1 } })
    expect(states).toEqual(['open'])
    expect(frames).toEqual([1])
    const done = w.unwatch()
    t.answer({})
    await done
    expect(t.sent.at(-1)?.method).toBe('browser.unwatch')
    t.push({ method: 'browser.frame', params: { subscriptionId: 'sub_1', tab: 1, data: '/9j/', width: 1280, height: 800, seq: 2 } })
    expect(frames).toEqual([1])
  })

  it('skips a notification it does not know', async () => {
    const t = fake()
    await connect(t)
    expect(() => t.push({ method: 'session.future', params: { subscriptionId: 'x' } })).not.toThrow()
  })
})

describe('follow', () => {
  it('tells a subscriber about a child that cannot be followed, and stays subscribed', async () => {
    const t = fake()
    const c = await connect(t)
    const lost: string[] = []
    const entries: number[] = []
    const subscribing = c.subscribe(
      { sessionId: 's', tree: true },
      { onEntry: (e) => entries.push(e.seq), onUnfollowed: (child) => lost.push(`${child.sessionId} ${child.code}`) },
    )
    t.answer(snapshot('a', 0))
    await subscribing
    t.push({ method: 'session.unfollowed', params: { subscriptionId: 'a', sessionId: 'c', code: 'not_found', message: 'gone' } })
    t.push({ method: 'session.entry', params: { subscriptionId: 'a', entry: entry(1) } })
    expect(lost).toEqual(['c not_found'])
    expect(entries).toEqual([1])
  })

  it('resubscribes from its cursor after a gap, and applies nothing twice', async () => {
    const t = fake()
    const c = await connect(t)
    const rows: number[] = []
    const opening = follow(c, 's', { from: 0, onChange: (s) => rows.splice(0, rows.length, ...s.rows.map((r) => r.seq)) })
    t.answer(snapshot('a', 2))
    await opening
    t.push({ method: 'session.entry', params: { subscriptionId: 'a', entry: entry(1) } })
    t.push({ method: 'session.entry', params: { subscriptionId: 'a', entry: entry(2) } })
    t.push({ method: 'session.gap', params: { subscriptionId: 'a', sessionId: 's', lastSeq: 2 } })
    await tick()
    const again = t.sent.at(-1)
    expect(again?.method).toBe('session.subscribe')
    expect(again?.params.from).toBe(3)
    t.answer(snapshot('b', 3))
    await tick()
    t.push({ method: 'session.entry', params: { subscriptionId: 'b', entry: entry(2) } })
    t.push({ method: 'session.entry', params: { subscriptionId: 'b', entry: entry(3) } })
    expect(rows).toEqual([1, 2, 3])
  })

  it('stops its entries after stop', async () => {
    const t = fake()
    const c = await connect(t)
    let changes = 0
    const opening = follow(c, 's', { from: 0, onChange: () => changes++ })
    t.answer(snapshot('a', 0))
    const feed = await opening
    const before = changes
    feed.stop()
    t.answer({})
    t.push({ method: 'session.entry', params: { subscriptionId: 'a', entry: entry(1) } })
    expect(changes).toBe(before)
  })
})

describe('follow ends', () => {
  it('tells onClose when the resubscribe after a gap fails', async () => {
    const t = fake()
    const c = await connect(t)
    let ended: Error | undefined
    const opening = follow(c, 's', { from: 0, onChange: () => {}, onClose: (e) => (ended = e) })
    t.answer(snapshot('a', 0))
    await opening
    t.push({ method: 'session.gap', params: { subscriptionId: 'a', sessionId: 's', lastSeq: 0 } })
    await tick()
    t.push({ id: t.sent.at(-1)?.id, error: { code: -32000, message: 'gone', data: { code: 'not_found' } } })
    await tick()
    expect(ended).toBeInstanceOf(RpcError)
  })

  it('leaves no subscription behind when stop comes during a resubscribe', async () => {
    const t = fake()
    const c = await connect(t)
    const opening = follow(c, 's', { from: 0, onChange: () => {} })
    t.answer(snapshot('a', 0))
    const feed = await opening
    t.push({ method: 'session.gap', params: { subscriptionId: 'a', sessionId: 's', lastSeq: 0 } })
    await tick()
    feed.stop() // the resubscribe is still waiting for its answer
    t.answer(snapshot('b', 0))
    await tick()
    const last = t.sent.at(-1)
    expect(last?.method).toBe('session.unsubscribe')
    expect(last?.params).toEqual({ subscriptionId: 'b' })
  })
})

describe('close listeners', () => {
  it('runs every listener and closes the transport even when one throws', async () => {
    const t = fake()
    const c = await connect(t)
    let closes = 0
    t.close = () => {
      closes++
    }
    let later = false
    c.onClose(() => {
      throw new Error('listener bug')
    })
    c.onClose(() => (later = true))
    expect(() => t.onFrame?.('not json {')).not.toThrow() // a bad frame closes the connection
    expect(later).toBe(true)
    expect(closes).toBe(1)
  })
})

describe('follow onClose', () => {
  it('does not call onClose when the connection drops during the first open', async () => {
    const t = fake()
    const c = await connect(t)
    let ends = 0
    const opening = follow(c, 's', { from: 0, onChange: () => {}, onClose: () => ends++ }).catch((x: unknown) => x)
    t.onClose?.(new Error('gone')) // the first subscribe is still in flight
    expect(await opening).toBeInstanceOf(ClosedError)
    await tick()
    expect(ends).toBe(0)
  })

  it('stops listening when the first open fails, and does not tell onClose', async () => {
    const t = fake()
    const c = await connect(t)
    let ends = 0
    const opening = follow(c, 's', { from: 0, onChange: () => {}, onClose: () => ends++ }).catch((x: unknown) => x)
    t.push({ id: t.sent.at(-1)?.id, error: { code: -32000, message: 'no', data: { code: 'not_found' } } })
    expect(await opening).toBeInstanceOf(RpcError)
    t.onClose?.(new Error('later'))
    await tick()
    expect(ends).toBe(0)
  })

  it('fires once when the connection closes during a resubscribe', async () => {
    const t = fake()
    const c = await connect(t)
    let ends = 0
    const opening = follow(c, 's', { from: 0, onChange: () => {}, onClose: () => ends++ })
    t.answer(snapshot('a', 0))
    await opening
    t.push({ method: 'session.gap', params: { subscriptionId: 'a', sessionId: 's', lastSeq: 0 } })
    await tick()
    t.onClose?.(new Error('gone')) // fails the resubscribe too
    await tick()
    expect(ends).toBe(1)
  })

  it('fires once when a resubscribe fails and the connection closes later', async () => {
    const t = fake()
    const c = await connect(t)
    let ends = 0
    const opening = follow(c, 's', { from: 0, onChange: () => {}, onClose: () => ends++ })
    t.answer(snapshot('a', 0))
    await opening
    t.push({ method: 'session.gap', params: { subscriptionId: 'a', sessionId: 's', lastSeq: 0 } })
    await tick()
    t.push({ id: t.sent.at(-1)?.id, error: { code: -32000, message: 'gone', data: { code: 'not_found' } } })
    await tick()
    t.onClose?.(new Error('later'))
    await tick()
    expect(ends).toBe(1)
  })
})

describe('follow earlier', () => {
  const open = async () => {
    const t = fake()
    const c = await connect(t)
    let ids: string[] = []
    let start = -1
    const opening = follow(c, 's', {
      from: 5,
      onChange: (s) => {
        ids = s.rows.map((r) => r.item.id)
        start = s.windowStart
      },
    })
    t.answer(snapshot('a', 6))
    const feed = await opening
    t.push({ method: 'session.entry', params: { subscriptionId: 'a', entry: entry(5) } })
    t.push({ method: 'session.entry', params: { subscriptionId: 'a', entry: entry(6) } })
    return { t, feed, ids: () => ids, start: () => start }
  }

  it('reads what is in front of the window and puts it there, then says there is no more', async () => {
    const { t, feed, ids, start } = await open()
    expect(start()).toBe(5)
    const loading = feed.earlier()
    await tick()
    expect(t.sent.at(-1)).toMatchObject({ method: 'session.read', params: { sessionId: 's', from: 1, limit: 4 } })
    t.answer({ entries: [1, 2, 3, 4].map(entry), next: 5 })
    await loading
    expect(ids()).toEqual(['i1', 'i2', 'i3', 'i4', 'i5', 'i6'])
    expect(start()).toBe(0)
    const sentSoFar = t.sent.length
    await feed.earlier()
    expect(t.sent).toHaveLength(sentSoFar)
  })

  it('asks again for what a short answer left out, and reads one stretch at a time', async () => {
    const { t, feed, ids } = await open()
    const first = feed.earlier(3)
    const second = feed.earlier(3)
    expect(second).toBe(first)
    await tick()
    expect(t.sent.at(-1)?.params).toMatchObject({ from: 2, limit: 3 })
    t.answer({ entries: [2].map(entry), next: 3 })
    await tick()
    expect(t.sent.at(-1)?.params).toMatchObject({ from: 3, limit: 2 })
    t.answer({ entries: [3, 4].map(entry), next: 5 })
    await first
    expect(ids()).toEqual(['i2', 'i3', 'i4', 'i5', 'i6'])
  })

  it('leaves the store alone when the read fails, so it can be asked again', async () => {
    const { t, feed, ids, start } = await open()
    const loading = feed.earlier()
    await tick()
    t.push({ id: t.sent.at(-1)?.id, error: { code: -32000, message: 'gone', data: { code: 'not_found' } } })
    await expect(loading).rejects.toThrow()
    expect(ids()).toEqual(['i5', 'i6'])
    expect(start()).toBe(5)
    const again = feed.earlier()
    await tick()
    t.answer({ entries: [1, 2, 3, 4].map(entry), next: 5 })
    await again
    expect(start()).toBe(0)
  })

  it('keeps live entries that came in while it was reading', async () => {
    const { t, feed, ids } = await open()
    const loading = feed.earlier()
    await tick()
    t.push({ method: 'session.entry', params: { subscriptionId: 'a', entry: entry(7) } })
    t.answer({ entries: [1, 2, 3, 4].map(entry), next: 5 })
    await loading
    expect(ids()).toEqual(['i1', 'i2', 'i3', 'i4', 'i5', 'i6', 'i7'])
  })
})

describe('followRoster', () => {
  const row = (id: string, lastSeq: number) => ({ id, lastSeq })
  const request = { approvalId: 'a', title: 't', options: [], subject: { type: 'tool' } }

  it('does not call onClose when the connection drops during the first watch', async () => {
    const t = fake()
    const c = await connect(t)
    let ends = 0
    const opening = followRoster(c, () => {}, () => ends++).catch((x: unknown) => x)
    t.onClose?.(new Error('gone'))
    expect(await opening).toBeInstanceOf(ClosedError)
    await tick()
    expect(ends).toBe(0)
  })

  it('replaces a session on change, and clears an approval no longer listed', async () => {
    const t = fake()
    const c = await connect(t)
    let roster: Roster | undefined
    const opening = followRoster(c, (r) => (roster = r))
    t.answer({ subscriptionId: 'w', sessions: [row('s', 1)], approvals: [{ sessionId: 's', request }] })
    await opening
    expect(roster?.approvals.get('s')).toHaveLength(1)
    t.push({ method: 'daemon.session', params: { subscriptionId: 'w', session: row('s', 2), approvals: [] } })
    expect(roster?.sessions.get('s')?.lastSeq).toBe(2)
    expect(roster?.approvals.has('s')).toBe(false)
    t.push({ method: 'daemon.sessionRemoved', params: { subscriptionId: 'w', sessionId: 's' } })
    expect(roster?.sessions.size).toBe(0)
  })

  it('tracks person escalations from snapshots and watch changes', async () => {
    const t = fake()
    const c = await connect(t)
    let roster: Roster | undefined
    const opening = followRoster(c, (r) => (roster = r))
    const item = { id: 'e', text: 'Please choose', urgent: true, tainted: false }
    t.answer({ subscriptionId: 'w', sessions: [], approvals: [], escalations: [item] })
    await opening
    expect(roster?.escalations.get('e')?.text).toBe('Please choose')
    const other = { id: 'f', text: 'Also this', urgent: false, tainted: true }
    t.push({ method: 'daemon.escalations', params: { subscriptionId: 'w', added: [other] } })
    expect([...(roster?.escalations.keys() ?? [])]).toEqual(['e', 'f'])
    expect(roster?.escalations.get('f')?.tainted).toBe(true)
    t.push({ method: 'daemon.escalations', params: { subscriptionId: 'w', removed: ['e'] } })
    expect([...(roster?.escalations.keys() ?? [])]).toEqual(['f'])
    // Eviction and an addition can come as one change.
    t.push({ method: 'daemon.escalations', params: { subscriptionId: 'w', added: [item], removed: ['f'] } })
    expect([...(roster?.escalations.keys() ?? [])]).toEqual(['e'])
  })

  it('watches again after a resync, and takes the new snapshot whole', async () => {
    const t = fake()
    const c = await connect(t)
    let roster: Roster | undefined
    const opening = followRoster(c, (r) => (roster = r))
    t.answer({ subscriptionId: 'w', sessions: [row('old', 1)], approvals: null })
    await opening
    t.push({ method: 'daemon.resync', params: { subscriptionId: 'w' } })
    expect(t.sent.at(-1)?.method).toBe('daemon.watch')
    t.answer({ subscriptionId: 'x', sessions: [row('new', 1)], approvals: null })
    await tick()
    expect([...(roster?.sessions.keys() ?? [])]).toEqual(['new'])
  })

  it('applies a change that lands in the same read as the snapshot', async () => {
    const t = fake()
    const c = await connect(t)
    let roster: Roster | undefined
    const opening = followRoster(c, (r) => (roster = r))
    // Two frames in one tick, with no chance for the awaiting caller to run between.
    t.answer({ subscriptionId: 'w', sessions: [row('s', 1)], approvals: null })
    t.push({ method: 'daemon.session', params: { subscriptionId: 'w', session: row('s', 2), approvals: [] } })
    await opening
    expect(roster?.sessions.get('s')?.lastSeq).toBe(2)
  })

  it('tells onClose when the watch after a resync fails, and only once', async () => {
    const t = fake()
    const c = await connect(t)
    let ends = 0
    let error: Error | undefined
    const opening = followRoster(c, () => {}, (e) => {
      ends++
      error = e
    })
    t.answer({ subscriptionId: 'w', sessions: [], approvals: null })
    await opening
    t.push({ method: 'daemon.resync', params: { subscriptionId: 'w' } })
    t.push({ id: t.sent.at(-1)?.id, error: { code: -32000, message: 'no', data: { code: 'busy' } } })
    await tick()
    t.onClose?.(new Error('later'))
    await tick()
    expect(error).toBeInstanceOf(RpcError)
    expect(ends).toBe(1)
  })
})
