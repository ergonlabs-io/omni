import type { Transport } from '@ergonlabs/omni-client'
import { describe, expect, it } from 'vitest'
import { about, busy, rpc } from './ask'

type Answer = { result?: unknown; error?: { code: number; message: string; data?: { code: string } } }

// A daemon of protocol 0, the one before this app's: it answers what every build does.
function oldDaemon(answers: Record<string, (params: Record<string, unknown>) => Answer>) {
  const said: { method: string; params: Record<string, unknown> }[] = []
  const transport: Transport = {
    send: (frame) => {
      const m = JSON.parse(frame) as { id: number; method: string; params: Record<string, unknown> }
      said.push({ method: m.method, params: m.params })
      const answer = answers[m.method]?.(m.params) ?? { error: { code: -32601, message: 'no such method', data: { code: 'method_not_found' } } }
      queueMicrotask(() => transport.onFrame?.(JSON.stringify({ jsonrpc: '2.0', id: m.id, ...answer })))
    },
    close: () => {},
    onFrame: undefined,
    onClose: undefined,
  }
  return { transport, said }
}

const client = { name: 'omni-desktop-check', version: '0.2.0' }

describe('asking a daemon of another protocol', () => {
  it('learns its version with no hello', async () => {
    const d = oldDaemon({ 'daemon.version': () => ({ result: { version: '0.1.0', protocol: 0 } }) })
    expect(await about(rpc(d.transport, 1000))).toEqual({ version: '0.1.0', protocol: 0, protocols: undefined })
    expect(d.said.map((s) => s.method)).toEqual(['daemon.version'])
  })

  it('says hello in its protocol, and counts what omni counts', async () => {
    const d = oldDaemon({
      'daemon.hello': () => ({ result: {} }),
      'session.list': (p) =>
        p.cursor
          ? { result: { sessions: [{ id: 's3', kind: 'wrapped', state: 'running' }] } }
          : {
              result: {
                sessions: [
                  { id: 's1', name: 'fix tests', kind: 'native', state: 'running' },
                  { id: 's2', kind: 'wrapped', state: 'requires_action' },
                  { id: 's4', kind: 'native', state: 'idle' },
                  { id: 's5', kind: 'native', state: 'waiting_for_capacity' },
                ],
                nextCursor: 'c',
              },
            },
      'task.list': () => ({ result: { tasks: [{}, {}] } }),
      'schedule.list': () => ({ result: { schedules: [{ state: 'active' }, { state: 'paused' }] } }),
    })
    const lines = await busy(rpc(d.transport, 1000), 0, client)
    expect(d.said[0]).toEqual({ method: 'daemon.hello', params: { protocol: 0, client } })
    expect(lines).toEqual([
      'session “fix tests” is in the middle of a turn',
      'session s2 is waiting for an answer',
      'session s5 is in the middle of a turn',
      '2 background tasks are unfinished',
      '1 schedule is active, and a restart holds each until you resume it',
    ])
  })

  it('takes a method an older daemon lacks as nothing there', async () => {
    const d = oldDaemon({ 'daemon.hello': () => ({ result: {} }), 'session.list': () => ({ result: { sessions: [] } }) })
    expect(await busy(rpc(d.transport, 1000), 0, client)).toEqual([])
  })

  it('fails on any other refusal, so nobody guesses', async () => {
    const d = oldDaemon({
      'daemon.hello': () => ({ result: {} }),
      'session.list': () => ({ result: { sessions: [] } }),
      'task.list': () => ({ error: { code: -32000, message: 'store damaged', data: { code: 'internal' } } }),
    })
    await expect(busy(rpc(d.transport, 1000), 0, client)).rejects.toThrow('store damaged')
  })
})
