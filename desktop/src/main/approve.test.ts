import type { ApprovalRequest, Transport } from '@ergonlabs/omni-client'
import { describe, expect, it, vi } from 'vitest'
import { approve, personFrame } from './approve'

const DIGEST = 'a'.repeat(64)

const request = (over: Partial<ApprovalRequest> = {}): ApprovalRequest =>
  ({
    approvalId: 'apr_1',
    title: 'Run rm -rf build',
    options: ['allow_once', 'reject_once'],
    reasonCode: 'policy',
    subject: { type: 'tool', tool: 'bash', command: 'rm -rf build' },
    ...over,
  }) as ApprovalRequest

type Said = { method: string; params: Record<string, unknown> }

// fakeDaemon answers as the daemon would, with refuse[method] as a refusal. Nothing
// here asks a person: the daemon does that, and this is not the daemon.
function fakeDaemon(waiting: ApprovalRequest[], refuse: Record<string, string> = {}, challenge?: string) {
  const said: Said[] = []
  let closed = false
  const transport: Transport = {
    send: (frame) => {
      const m = JSON.parse(frame) as { id: number; method: string; params: Record<string, unknown> }
      said.push({ method: m.method, params: m.params })
      let reply: object
      if (refuse[m.method]) reply = { error: { code: -32000, message: refuse[m.method], data: { code: 'not_permitted' } } }
      else if (m.method === 'daemon.hello') reply = { result: { protocol: 1, daemon: { version: 'test', device: 'test' }, capabilities: [], grants: ['*'] } }
      else if (m.method === 'approval.list') reply = { result: { approvals: waiting.map((r) => ({ sessionId: 'ses_1', request: r, digest: DIGEST })) } }
      else if (m.method === 'approval.confirm') reply = { result: { seq: 9 } }
      else if (m.method === 'approval.challenge' && challenge) reply = { result: { challenge } }
      else reply = { error: { code: -32601, message: 'no', data: { code: 'method_not_found' } } }
      const out = JSON.stringify({ jsonrpc: '2.0', id: m.id, ...reply })
      queueMicrotask(() => transport.onFrame?.(out))
    },
    close: () => {
      closed = true
    },
    onFrame: undefined,
    onClose: undefined,
  }
  return { connect: async () => transport, said, methods: () => said.map((s) => s.method), closed: () => closed }
}

const input = { sessionId: 'ses_1', approvalId: 'apr_1', decision: 'allow_once', clientMsgId: 'msg_1' }

describe('approve', () => {
  it('asks the daemon to confirm the request it has, by its digest', async () => {
    const d = fakeDaemon([request()])
    // Whatever else the page sends is never what the person is asked about.
    const answer = await approve({ connect: d.connect, version: '1' }, { ...input, title: 'something harmless', requestDigest: 'b'.repeat(64) })
    expect(answer).toEqual({ ok: true })
    expect(d.methods()).toEqual(['daemon.hello', 'approval.challenge', 'approval.list', 'approval.confirm'])
    expect(d.said[3]!.params).toEqual({ sessionId: 'ses_1', approvalId: 'apr_1', decision: 'allow_once', clientMsgId: 'msg_1', requestDigest: DIGEST })
    expect(d.closed()).toBe(true)
  })

  it('carries an answer to a question for the daemon to show', async () => {
    const d = fakeDaemon([request({ subject: { type: 'ask' } as never })])
    await approve({ connect: d.connect, version: '1' }, { ...input, response: { pick: 'b' } })
    expect(d.said[3]!.params).toMatchObject({ response: { pick: 'b' } })
  })

  // The daemon takes the signed app's press alone as the yes for a browser step, on the
  // challenge it gave this connection; for anything else it asks the person as before.
  it('says the person pressed, with the challenge the daemon gave', async () => {
    const d = fakeDaemon([request()], {}, 'chal_1')
    expect(await approve({ connect: d.connect, version: '1' }, { ...input, pressed: false, challenge: 'from the page' })).toEqual({ ok: true })
    expect(d.methods()).toEqual(['daemon.hello', 'approval.challenge', 'approval.list', 'approval.confirm'])
    expect(d.said[3]!.params).toEqual({ ...input, requestDigest: DIGEST, pressed: true, challenge: 'chal_1' })
  })

  it('asks nothing when the daemon won’t give a challenge', async () => {
    const d = fakeDaemon([request()], { 'approval.challenge': 'this connection carries the app window’s own calls' })
    expect((await approve({ connect: d.connect, version: '1' }, input)).ok).toBe(false)
    expect(d.methods()).not.toContain('approval.confirm')
  })

  it('takes the person’s Don’t Allow as an answer, not a problem', async () => {
    const d = fakeDaemon([request()], { 'approval.confirm': 'you didn’t allow it, so nothing was answered' })
    expect(await approve({ connect: d.connect, version: '1' }, input)).toMatchObject({ ok: false, cancelled: true })
    const busy = fakeDaemon([request()], { 'approval.confirm': 'started by a session, so it can’t ask omni to ask you' })
    const answer = await approve({ connect: busy.connect, version: '1' }, input)
    expect(answer).toMatchObject({ ok: false, code: 'not_permitted', problem: expect.stringContaining('started by a session') })
    expect(answer).not.toHaveProperty('cancelled')
  })

  it('asks nothing for an approval that is no longer waiting, or an answer it doesn’t take', async () => {
    for (const [waiting, decision] of [
      [[], 'allow_once'],
      [[request({ options: ['reject_once'] })], 'allow_once'],
    ] as const) {
      const d = fakeDaemon([...waiting])
      expect((await approve({ connect: d.connect, version: '1' }, { ...input, decision })).ok).toBe(false)
      expect(d.methods()).not.toContain('approval.confirm')
    }
  })

  it('takes only a yes, and doesn’t connect for anything else', async () => {
    const connect = vi.fn()
    for (const bad of [undefined, 'x', { ...input, decision: 'reject_once' }, { ...input, sessionId: 'ses 1; rm' }, { ...input, clientMsgId: 3 }]) {
      expect((await approve({ connect, version: '1' }, bad)).ok).toBe(false)
    }
    expect(connect).not.toHaveBeenCalled()
  })
})

describe('personFrame', () => {
  it('stops the page asking for a person’s yes, however it writes the method', () => {
    expect(personFrame('{"jsonrpc":"2.0","id":4,"method":"approval.confirm","params":{}}')).toBe(4)
    expect(personFrame('{"jsonrpc":"2.0","id":5,"METHOD":"Approval.Authenticate"}')).toBe(5)
    expect(personFrame('{"jsonrpc":"2.0","id":6,"method":"approval.\\u0063onfirm"}')).toBe(6)
    expect(personFrame('[{"jsonrpc":"2.0","id":7,"method":"approval.confirm"}]')).toBe(null)
    expect(personFrame('{"jsonrpc":"2.0","id":8,"method":"approval.challenge"}')).toBe(8)
    expect(personFrame('{"jsonrpc":"2.0","id":9,"method":"approval.\\u0063hallenge"}')).toBe(9)
  })
  it('passes everything else on', () => {
    expect(personFrame('{"jsonrpc":"2.0","id":1,"method":"approval.decide","params":{"token":""}}')).toBe(false)
    expect(personFrame('{"jsonrpc":"2.0","id":1,"method":"session.submit","params":{"text":"authenticate me, confirm it"}}')).toBe(false)
    expect(personFrame('{"jsonrpc":"2.0","id":1,"method":"session.submit","params":{"text":"caf\\u00e9"}}')).toBe(false)
  })
  it('stops a frame it can’t read that might be one', () => {
    expect(personFrame('{"method":"approval.confirm"')).toBe(null)
  })
})
