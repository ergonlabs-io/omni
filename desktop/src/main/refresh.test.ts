import { describe, expect, it } from 'vitest'
import { type Deps, explain, refresh, type Running, untilAsked } from './refresh'

const run = (version: string, busy: string[] | undefined = []): Running => ({ version, protocol: 1, busy })

function world(over: Partial<Deps> & { running?: Running | null; ours?: boolean | null; yes?: boolean; comesUp?: string | null } = {}) {
  const calls: string[] = []
  let clock = 0
  let alive = true
  const deps: Deps = {
    probe: async () => (over.running === null ? undefined : (over.running ?? run('0.1.0'))),
    owner: () => (over.ours === null ? undefined : { pid: 77, ours: over.ours ?? true }),
    agree: async (from) => {
      calls.push(`ask ${from}`)
      return over.yes ?? false
    },
    terminate: (pid) => {
      calls.push(`term ${pid}`)
      alive = false
    },
    gone: () => !alive,
    restart: async () => {
      calls.push('restart')
      return over.comesUp === null ? undefined : (over.comesUp ?? '0.2.0')
    },
    now: () => clock,
    sleep: async (ms) => {
      clock += ms
    },
    ...over,
  }
  return { deps, calls }
}

describe('refresh', () => {
  it('leaves a daemon that is already current', async () => {
    const w = world({ running: run('0.2.0', ['a', 'b']) })
    expect(await refresh('0.2.0', w.deps)).toEqual({ kind: 'current' })
    expect(w.calls).toEqual([])
  })

  it('never replaces a newer one, even when asked', async () => {
    const w = world({ running: run('0.3.0'), ours: false })
    expect(await refresh('0.2.0', w.deps)).toEqual({ kind: 'newer', version: '0.3.0' })
    expect(await refresh('0.2.0', w.deps, true)).toEqual({ kind: 'newer', version: '0.3.0' })
    expect(w.calls).toEqual([])
  })

  it('takes a build from a checkout as after its tag, as omni does', async () => {
    const w = world({ running: run('0.2.0-5-gabcdef0') })
    expect(await refresh('0.2.0', w.deps)).toEqual({ kind: 'newer', version: '0.2.0-5-gabcdef0' })
  })

  it('restarts an older one of ours when nothing is working', async () => {
    const w = world()
    expect(await refresh('0.2.0', w.deps)).toEqual({ kind: 'restarted', from: '0.1.0' })
    expect(w.calls).toEqual(['term 77', 'restart'])
  })

  it('waits while something is working, and says what', async () => {
    const w = world({ running: run('0.1.0', ['session “a” is in the middle of a turn', '1 schedule is active']) })
    expect(await refresh('0.2.0', w.deps)).toEqual({ kind: 'waiting', from: '0.1.0', busy: ['session “a” is in the middle of a turn', '1 schedule is active'] })
    expect(w.calls).toEqual([])
  })

  it('asks again before stopping, because a session may have started', async () => {
    let n = 0
    const w = world({ probe: async () => run('0.1.0', n++ === 0 ? [] : ['x']) })
    expect(await refresh('0.2.0', w.deps)).toEqual({ kind: 'waiting', from: '0.1.0', busy: ['x'] })
    expect(w.calls).toEqual([])
  })

  it('asks the person before restarting a daemon they started', async () => {
    const no = world({ ours: false })
    expect(await refresh('0.2.0', no.deps)).toEqual({ kind: 'kept', from: '0.1.0', why: 'declined' })
    expect(no.calls).toEqual(['ask 0.1.0'])

    const yes = world({ ours: false, yes: true })
    expect(await refresh('0.2.0', yes.deps)).toEqual({ kind: 'restarted', from: '0.1.0' })
    expect(yes.calls).toEqual(['ask 0.1.0', 'term 77', 'restart'])
  })

  it('does not ask while their daemon is working', async () => {
    const w = world({ ours: false, running: run('0.1.0', ['x']) })
    expect((await refresh('0.2.0', w.deps)).kind).toBe('waiting')
    expect(w.calls).toEqual([])
  })

  it('takes a press of Restart as the yes', async () => {
    const w = world({ ours: false })
    expect(await refresh('0.2.0', w.deps, true)).toEqual({ kind: 'restarted', from: '0.1.0' })
    expect(w.calls).toEqual(['term 77', 'restart'])
  })

  it('does not touch a daemon it cannot identify', async () => {
    const w = world({ ours: null })
    expect(await refresh('0.2.0', w.deps)).toEqual({ kind: 'kept', from: '0.1.0', why: 'no-owner' })
  })

  it('does not touch one that cannot say what it is doing', async () => {
    const w = world({ running: { version: '0.1.0', protocol: 0, busy: undefined } })
    expect(await refresh('0.2.0', w.deps)).toEqual({ kind: 'kept', from: '0.1.0', why: 'unreadable' })
    expect(w.calls).toEqual([])
  })

  it('leaves a version it cannot order, unless asked', async () => {
    const w = world({ running: run('dev') })
    expect(await refresh('0.2.0', w.deps)).toEqual({ kind: 'unordered', version: 'dev' })
    expect(w.calls).toEqual([])
    expect((await refresh('0.2.0', w.deps, true)).kind).toBe('restarted')
  })

  it('never forces a daemon that will not stop', async () => {
    const w = world({ gone: () => false })
    expect(await refresh('0.2.0', w.deps)).toEqual({ kind: 'kept', from: '0.1.0', why: 'wont-stop' })
    expect(w.calls).toEqual(['term 77'])
  })

  it('reports a new daemon that does not come up', async () => {
    const w = world({ comesUp: null })
    expect(await refresh('0.2.0', w.deps)).toEqual({ kind: 'kept', from: '0.1.0', why: 'wont-start' })
  })

  it('reports when something else brings the old one back', async () => {
    const w = world({ comesUp: '0.1.0' })
    expect(await refresh('0.2.0', w.deps)).toEqual({ kind: 'kept', from: '0.1.0', why: 'came-back', now: '0.1.0' })
  })

  it('does nothing when no daemon answers', async () => {
    expect(await refresh('0.2.0', world({ running: null }).deps)).toEqual({ kind: 'none' })
  })
})

describe('untilAsked', () => {
  // The window waits on this before it connects. A daemon the person started stays in
  // use while they decide, so the wait ends when the question is put, not when answered.
  it('ends when the check stops to ask about the person’s daemon, without an answer', async () => {
    let asked = 0
    let stopped = 0
    const never = new Promise<boolean>(() => {})
    const check = untilAsked((asking) =>
      refresh('0.2.0', {
        ...world({ ours: false }).deps,
        agree: () => {
          asked++
          asking()
          return never
        },
        terminate: () => {
          stopped++
        },
      }),
    )
    const ended = await Promise.race([check.then(() => 'ended'), new Promise((done) => setTimeout(() => done('still waiting'), 50))])
    expect(ended).toBe('ended')
    expect(asked).toBe(1)
    expect(stopped).toBe(0)
  })

  it('waits for an old daemon of ours to be replaced', async () => {
    const w = world()
    let restarted = false
    await untilAsked(() => refresh('0.2.0', { ...w.deps, restart: async () => ((restarted = true), '0.2.0') }))
    expect(restarted).toBe(true)
  })

  it('ends when the check fails', async () => {
    await expect(untilAsked(() => Promise.reject(new Error('no')))).resolves.toBeUndefined()
  })
})

describe('explain', () => {
  it('says nothing unless the daemon was left old against the person’s wishes', () => {
    expect(explain({ kind: 'restarted', from: '0.1.0' }, '0.2.0')).toBeUndefined()
    expect(explain({ kind: 'waiting', from: '0.1.0', busy: ['x'] }, '0.2.0')).toBeUndefined()
    expect(explain({ kind: 'kept', from: '0.1.0', why: 'declined' }, '0.2.0')).toBeUndefined()
  })
  it('names both versions', () => {
    const text = explain({ kind: 'kept', from: '0.1.0', why: 'wont-stop' }, '0.2.0')
    expect(text?.detail).toContain('0.1.0')
    expect(text?.detail).toContain('0.2.0')
  })
})
