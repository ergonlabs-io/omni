import { describe, expect, it } from 'vitest'
import { connectionStates } from '../renderer/src/Connection'
import { type Check, CRASH_MS, type Daemon, type Deps, type Exit, START_MS, startupCheck } from './startup'

type Run = { exit?: Exit; log?: string; comesUp?: boolean; afterMs?: number }

// A clock that moves only when the check sleeps, and a daemon that does what the
// test says.
function world(runs: Run[], over: Partial<Deps> & { up?: boolean } = {}) {
  let time = 1000
  let up = over.up ?? false
  const started: Daemon[] = []
  const stopped: number[] = []
  const deps: Deps = {
    answering: async () => up,
    bundled: () => true,
    start: () => {
      const run = runs[started.length] ?? {}
      const at = time + (run.afterMs ?? 0)
      const daemon: Daemon = {
        exited: run.exit ? Promise.resolve(run.exit) : new Promise(() => {}),
        stop: () => stopped.push(started.indexOf(daemon)),
        log: () => run.log ?? '',
      }
      started.push(daemon)
      if (run.comesUp) deps.answering = async () => up || time >= at
      return daemon
    },
    now: () => time,
    sleep: async (ms) => {
      time += ms
    },
    ...over,
  }
  return {
    deps,
    check: startupCheck(deps),
    started,
    stopped,
    wait: (ms: number) => (time += ms),
    setUp: (on: boolean) => {
      up = on
      deps.answering = async () => up
    },
  }
}

describe('startupCheck', () => {
  it('leaves a daemon that is already answering alone', async () => {
    const w = world([], { up: true })
    expect(await w.check()).toEqual({ state: 'answering' })
    expect(w.started).toHaveLength(0)
  })

  it('starts the bundled daemon when nothing answers', async () => {
    const w = world([{ comesUp: true, afterMs: 400 }])
    expect(await w.check()).toEqual({ state: 'answering' })
    expect(w.started).toHaveLength(1)
  })

  it('never starts anything in a build with no daemon', async () => {
    const w = world([], { bundled: () => undefined })
    expect(await w.check()).toEqual({ state: 'unreachable' })
    expect(w.started).toHaveLength(0)
  })

  it('says the app is damaged when the daemon is missing or will not run', async () => {
    expect((await world([], { bundled: () => false }).check()).state).toBe('damaged')
    const w = world([{ exit: { code: null, signal: null, unrunnable: 'spawn EACCES' } }])
    expect(await w.check()).toEqual({ state: 'damaged', detail: 'spawn EACCES' })
  })

  it('gives the daemon’s last words when it exits', async () => {
    const log = `line\n`.repeat(30) + 'error: socket exists and is not a socket\n'
    const result = await world([{ exit: { code: 69, signal: null }, log }]).check()
    expect(result.state).toBe('failed')
    expect((result as { detail: string }).detail.split('\n')).toHaveLength(12)
    expect((result as { detail: string }).detail).toMatch(/not a socket$/)
  })

  it('says how a silent daemon ended, or why it never ran', async () => {
    expect(await world([{ exit: { code: null, signal: 'SIGKILL' } }]).check()).toEqual({
      state: 'failed',
      detail: 'It was stopped by SIGKILL.',
    })
    expect(await world([{ exit: { code: null, signal: null, reason: 'ENOTDIR' } }]).check()).toEqual({
      state: 'failed',
      detail: 'ENOTDIR',
    })
  })

  it('waits for a daemon someone else is starting when it loses the lock', async () => {
    const w = world([{ exit: { code: 69, signal: null }, log: 'error: daemon already running\n', comesUp: true, afterMs: 3000 }])
    expect(await w.check()).toEqual({ state: 'answering' })
  })

  it('calls it stuck when the lock is held and nothing ever answers', async () => {
    const w = world([{ exit: { code: 69, signal: null }, log: 'error: daemon already running (pid 7)\n' }])
    expect(await w.check()).toEqual({ state: 'stuck', detail: 'error: daemon already running (pid 7)' })
    expect(w.stopped).toHaveLength(0)
  })

  it('stops only a daemon of its own that never answers', async () => {
    const w = world([{}])
    const result = await w.check()
    expect(result).toEqual({ state: 'failed', detail: `It didn't answer in ${START_MS / 1000}s.` })
    expect(w.stopped).toEqual([0])
  })

  it('keeps a failure until someone retries, and only then starts again', async () => {
    const w = world([{ exit: { code: 1, signal: null }, log: 'boom' }, { comesUp: true }])
    const failed = await w.check()
    expect(await w.check()).toEqual(failed)
    expect(w.started).toHaveLength(1)
    expect(await w.check(true)).toEqual({ state: 'answering' })
    expect(w.started).toHaveLength(2)
  })

  it('clears a failure when a daemon turns up by itself', async () => {
    const w = world([{ exit: { code: 1, signal: null }, log: 'boom' }])
    await w.check()
    w.setUp(true)
    expect(await w.check()).toEqual({ state: 'answering' })
    w.setUp(false)
    w.wait(CRASH_MS)
    await w.check()
    expect(w.started).toHaveLength(2)
  })

  it('brings back a daemon that stopped long after it started', async () => {
    const w = world([{ comesUp: true }, { comesUp: true }])
    await w.check()
    w.setUp(false)
    w.wait(CRASH_MS)
    expect(await w.check()).toEqual({ state: 'answering' })
    expect(w.started).toHaveLength(2)
  })

  it('stops restarting a daemon that keeps dying', async () => {
    const w = world([{ comesUp: true }])
    await w.check()
    w.setUp(false)
    w.wait(CRASH_MS - 1)
    expect((await w.check()).state).toBe('failed')
    expect(await w.check()).toMatchObject({ state: 'failed' })
    expect(w.started).toHaveLength(1)
  })

  it('starts once when two callers ask together', async () => {
    const w = world([{ comesUp: true, afterMs: 200 }])
    const [a, b] = await Promise.all([w.check(), w.check()])
    expect(a).toEqual(b)
    expect(w.started).toHaveLength(1)
  })

  it('has a screen for every state it can report', () => {
    const states: Check['state'][] = ['unreachable', 'diskimage', 'damaged', 'stuck', 'failed']
    for (const state of states) expect(connectionStates.find((c) => c.id === state)?.action).toBeTruthy()
  })
})
