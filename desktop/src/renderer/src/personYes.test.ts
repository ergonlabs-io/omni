import { RpcError } from '@ergonlabs/omni-client'
import { describe, expect, it, vi } from 'vitest'
import { decideAs } from './personYes'

const input = (decision: string) => ({ sessionId: 'ses_1', approvalId: 'apr_1', decision, clientMsgId: 'm1' })
const refusedFor = (code: string) => new RpcError(-32000, 'refused', { code } as never)

describe('decideAs', () => {
  it('sends a yes in a tainted session to the app’s own approval, never the usual way', async () => {
    const pipe = vi.fn(async () => {})
    const app = { decide: vi.fn(async () => ({ ok: true as const })) }
    expect(await decideAs({ tainted: true, app, pipe, input: input('allow_once') })).toBeUndefined()
    expect(pipe).not.toHaveBeenCalled()
    expect(app.decide).toHaveBeenCalledWith(input('allow_once'))
  })

  it('sends a no, and a yes in a clean session, the usual way', async () => {
    for (const [tainted, decision] of [
      [true, 'reject_once'],
      [false, 'allow_once'],
    ] as const) {
      const pipe = vi.fn(async () => {})
      const app = { decide: vi.fn() }
      await decideAs({ tainted, app, pipe, input: input(decision) })
      expect(pipe).toHaveBeenCalledOnce()
      expect(app.decide).not.toHaveBeenCalled()
    }
  })

  it('asks the app only when the daemon refuses a yes for want of a person', async () => {
    const app = { decide: vi.fn(async () => ({ ok: false as const, problem: 'p' })) }
    expect(await decideAs({ tainted: false, app, pipe: async () => Promise.reject(refusedFor('not_permitted')), input: input('allow_once') })).toBe('p')
    expect(await decideAs({ tainted: false, app, pipe: async () => Promise.reject(refusedFor('invalid_params')), input: input('allow_once') })).toBe('refused')
    expect(await decideAs({ tainted: false, app, pipe: async () => Promise.reject(refusedFor('not_permitted')), input: input('reject_once') })).toBe('refused')
    expect(app.decide).toHaveBeenCalledOnce()
  })

  it('says nothing when the person didn’t confirm, or someone answered first', async () => {
    const cancelled = { decide: async () => ({ ok: false as const, problem: 'Not allowed', cancelled: true }) }
    expect(await decideAs({ tainted: true, app: cancelled, pipe: async () => {}, input: input('allow_once') })).toBeUndefined()
    expect(await decideAs({ tainted: false, pipe: async () => Promise.reject(refusedFor('already_decided')), input: input('allow_once') })).toBeUndefined()
  })

  it('without the app, a tainted yes goes the usual way and the daemon’s refusal shows', async () => {
    expect(await decideAs({ tainted: true, pipe: async () => Promise.reject(refusedFor('not_permitted')), input: input('allow_once') })).toBe('refused')
  })

  it('tells onPaused how long the daemon won’t ask, and answers nothing', async () => {
    const now = Date.now()
    const onPaused = vi.fn()
    const app = { decide: vi.fn(async () => ({ ok: false as const, problem: 'you didn’t allow it', cancelled: true, retryAfterMs: 30000 })) }
    expect(await decideAs({ tainted: true, app, pipe: vi.fn(), input: input('allow_once'), onPaused })).toBeUndefined()
    expect(onPaused).toHaveBeenCalledOnce()
    expect(onPaused.mock.calls[0]![0]).toBeGreaterThanOrEqual(now + 30000)
    expect(app.decide).toHaveBeenCalledOnce()
    // A refusal that isn't the person's no keeps its own words as well as the wait: a press
    // read as too fast, or a card that shows no countdown, is never left unexplained.
    const waiting = { decide: vi.fn(async () => ({ ok: false as const, problem: 'omni won’t ask you for 20 seconds', retryAfterMs: 20000 })) }
    const heard = vi.fn()
    expect(await decideAs({ tainted: true, app: waiting, pipe: vi.fn(), input: input('allow_once'), onPaused: heard })).toBe('omni won’t ask you for 20 seconds')
    expect(heard).toHaveBeenCalledOnce()
    expect(await decideAs({ tainted: true, app: waiting, pipe: vi.fn(), input: input('allow_once') })).toBe('omni won’t ask you for 20 seconds')
  })
})
