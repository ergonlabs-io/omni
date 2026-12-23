import type { ApprovalRequest, Transport } from '@ergonlabs/omni-client'
import { describe, expect, it, vi } from 'vitest'
import { approve } from './approve'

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
function fakeDaemon(waiting: ApprovalRequest[], refuse: Record<string, string> = {}, challenge?: string, refusal: Record<string, unknown> = {}) {
  const said: Said[] = []
  let closed = false
  const transport: Transport = {
    send: (frame) => {
      const m = JSON.parse(frame) as { id: number; method: string; params: Record<string, unknown> }
      said.push({ method: m.method, params: m.params })
      let reply: object
      if (refuse[m.method]) reply = { error: { code: -32000, message: refuse[m.method], data: { code: 'not_permitted', ...refusal } } }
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
    expect(d.methods()).toEqual(['daemon.hello', 'approval.list', 'approval.confirm'])
    expect(d.said[2]!.params).toEqual({ sessionId: 'ses_1', approvalId: 'apr_1', decision: 'allow_once', clientMsgId: 'msg_1', requestDigest: DIGEST })
    expect(d.closed()).toBe(true)
  })

  it('carries an answer to a question for the daemon to show', async () => {
    const d = fakeDaemon([request({ subject: { type: 'ask' } as never })])
    await approve({ connect: d.connect, version: '1' }, { ...input, response: { pick: 'b' } })
    expect(d.said[2]!.params).toMatchObject({ response: { pick: 'b' } })
  })

  // The daemon takes the signed app's press alone as the yes for a browser step, on the
  // challenge it gave this connection; for anything else it asks the person as before.
  it('says the person pressed, with the challenge the daemon gave for that approval and answer', async () => {
    const d = fakeDaemon([request()], {}, 'chal_1')
    expect(await approve({ connect: d.connect, version: '1' }, { ...input, pressed: false, challenge: 'from the page' }, true)).toEqual({ ok: true })
    expect(d.methods()).toEqual(['daemon.hello', 'approval.challenge', 'approval.list', 'approval.confirm'])
    expect(d.said[1]!.params).toEqual({ sessionId: 'ses_1', approvalId: 'apr_1', decision: 'allow_once' })
    expect(d.said[3]!.params).toEqual({ ...input, requestDigest: DIGEST, pressed: true, challenge: 'chal_1' })
  })

  // A press the main process didn't bind to this approval's button says nothing of a
  // press, whatever the page sends: the daemon asks in its dialog.
  it('says no press when the press wasn’t on this approval’s button', async () => {
    const d = fakeDaemon([request()], {}, 'chal_1')
    expect(await approve({ connect: d.connect, version: '1' }, { ...input, pressed: true, challenge: 'from the page' })).toEqual({ ok: true })
    expect(d.methods()).toEqual(['daemon.hello', 'approval.list', 'approval.confirm'])
    expect(d.said[2]!.params).toEqual({ ...input, requestDigest: DIGEST })
  })

  it('asks nothing when the daemon won’t give a challenge', async () => {
    const d = fakeDaemon([request()], { 'approval.challenge': 'this connection carries the app window’s own calls' })
    expect((await approve({ connect: d.connect, version: '1' }, input, true)).ok).toBe(false)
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

  it('says a dialog nobody answered, which is not a Don’t Allow', async () => {
    const d = fakeDaemon([request()], { 'approval.confirm': 'omni’s confirmation wasn’t answered, so nothing was allowed' })
    const answer = await approve({ connect: d.connect, version: '1' }, input)
    expect(answer).toMatchObject({ ok: false, problem: expect.stringContaining('wasn’t answered') })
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

  it('says how long the daemon won’t ask after a no, and only when it says so', async () => {
    const paused = { reasonCode: 'asks_paused', retryAfterMs: 30000 }
    const no = fakeDaemon([request()], { 'approval.confirm': 'you didn’t allow it, so nothing was answered' }, undefined, paused)
    expect(await approve({ connect: no.connect, version: '1' }, input)).toMatchObject({ ok: false, cancelled: true, retryAfterMs: 30000 })
    const wait = fakeDaemon([request()], { 'approval.confirm': 'omni won’t ask you for 20 seconds' }, undefined, { ...paused, retryAfterMs: 20000 })
    expect(await approve({ connect: wait.connect, version: '1' }, input)).toMatchObject({ ok: false, code: 'not_permitted', retryAfterMs: 20000 })
    const other = fakeDaemon([request()], { 'approval.confirm': 'started by a session' }, undefined, { retryAfterMs: 20000 })
    expect(await approve({ connect: other.connect, version: '1' }, input)).not.toHaveProperty('retryAfterMs')
  })
})
