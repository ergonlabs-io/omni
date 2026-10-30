import { describe, expect, it } from 'vitest'
import { ClosedError, OmniClient, RpcError } from '../src/client.js'
import { follow } from '../src/follow.js'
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
    await expect(c.call('session.get', { sessionId: 'x' }, { timeoutMs: 5 })).rejects.toBeInstanceOf(ClosedError)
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

  it('skips a notification it does not know', async () => {
    const t = fake()
    await connect(t)
    expect(() => t.push({ method: 'session.future', params: { subscriptionId: 'x' } })).not.toThrow()
  })
})

describe('follow', () => {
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
