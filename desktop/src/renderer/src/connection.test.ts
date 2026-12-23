import type { OmniClient } from '@ergonlabs/omni-client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { DaemonStatus } from '../../main/refresh'
import { type ConnectionState, mismatchState } from './Connection'
import { type DaemonBridge, keepConnected } from './daemon'

const status = (over: Partial<DaemonStatus> = {}, daemon: Partial<NonNullable<DaemonStatus['daemon']>> = {}): DaemonStatus => ({
  app: '0.4.0',
  bundled: true,
  daemon: { version: '0.3.0', protocol: 0, ours: false, order: 'older', ...daemon },
  ...over,
})

describe('the mismatch screen', () => {
  const older = { message: 'omni-desktop 0.4.0 speaks protocol 1, newer than this daemon (omni 0.3.0) serves (0): update omni', update: 'daemon', range: { oldest: 0, newest: 0 } }

  it('names both versions, says the daemon is older, and offers a restart', () => {
    const s = mismatchState(older, status())
    expect(s.title).toBe('The background helper is older than this app')
    expect(s.body).toContain('omni 0.3.0. This app is 0.4.0.')
    expect(s.body).toContain('started outside this app')
    expect(s.act).toBe('restart')
    expect(s.detail).toBe(older.message)
  })

  it('says when a restart is waiting on work', () => {
    const s = mismatchState(older, status({ outcome: { kind: 'waiting', from: '0.3.0', busy: ['session “a” is in the middle of a turn'] } }))
    expect(s.body).toContain('waiting until this is done: session “a” is in the middle of a turn')
  })

  it('sends a build with no daemon of its own to the command line', () => {
    const s = mismatchState(older, status({ bundled: false }))
    expect(s.act).toBeUndefined()
    expect(s.body).toContain('omni daemon restart')
  })

  it('tells an older app to update itself, and never offers to replace a newer daemon', () => {
    const s = mismatchState({ message: 'x', update: 'client', range: { oldest: 2, newest: 3 } }, status({}, { version: '2.0.0', order: 'newer' }))
    expect(s.title).toBe('This app is older than the background helper')
    expect(s.body).toContain('omni 2.0.0.')
    expect(s.act).toBe('update')
  })

  it('still says something useful with nothing but the message', () => {
    const s = mismatchState({ message: 'no' }, undefined)
    expect(s.body).toContain('This app is a different version')
    expect(s.detail).toBe('no')
  })
})

// A bridge to a daemon that refuses this app's protocol until it is "restarted".
function fakeBridge() {
  let refuse = true
  let frameListener: ((id: number, frame: string) => void) | undefined
  let id = 0
  const bridge: DaemonBridge = {
    check: async () => ({ state: 'answering' }),
    status: async () => status(),
    restart: vi.fn(async () => {
      refuse = false
      return { outcome: { kind: 'restarted' as const, from: '0.3.0' } }
    }),
    checkUpdates: vi.fn(async () => {}),
    connect: async () => ++id,
    send: (to, frame) => {
      const m = JSON.parse(frame) as { id: number; method: string }
      const reply =
        m.method === 'daemon.hello' && refuse
          ? { error: { code: -32000, message: 'newer than this daemon serves (0): update omni', data: { code: 'version_mismatch', update: 'daemon', range: { oldest: 0, newest: 0 } } } }
          : { result: { protocol: 1, daemon: { version: '0.4.0', device: 'mac' }, capabilities: [], grants: ['*'] } }
      queueMicrotask(() => frameListener?.(to, JSON.stringify({ jsonrpc: '2.0', id: m.id, ...reply })))
    },
    close: () => {},
    onFrame: (l) => (frameListener = l),
    onClosed: () => {},
  }
  return bridge
}

describe('keepConnected and a mismatch', () => {
  afterEach(() => vi.useRealTimers())

  it('shows the mismatch, keeps trying, and connects after a restart', async () => {
    vi.useFakeTimers()
    const bridge = fakeBridge()
    const seen: (ConnectionState | undefined)[] = []
    let connected = false
    const c = keepConnected(bridge, (client, trouble) => {
      seen.push(trouble)
      if (client) connected = true
    })
    await vi.advanceTimersByTimeAsync(10)
    const mismatch = seen.at(-1)
    expect(mismatch?.id).toBe('mismatch')
    expect(mismatch?.act).toBe('restart')

    // It asks again on its own.
    const before = seen.length
    await vi.advanceTimersByTimeAsync(5000)
    expect(seen.length).toBeGreaterThan(before)
    expect(connected).toBe(false)

    c.act(mismatch as ConnectionState)
    await vi.advanceTimersByTimeAsync(10)
    expect(bridge.restart).toHaveBeenCalledOnce()
    expect(connected).toBe(true)
    c.stop()
  })

  it('looks for an update when this app is the older side', () => {
    const bridge = fakeBridge()
    const c = keepConnected(bridge, () => {})
    c.act({ id: 'mismatch', title: '', body: '', act: 'update' })
    expect(bridge.checkUpdates).toHaveBeenCalledOnce()
    c.stop()
  })
})

describe('keepConnected and a connection the daemon could not place', () => {
  afterEach(() => vi.useRealTimers())

  it('connects again after that refusal, and hands the refusal on', async () => {
    vi.useFakeTimers()
    let frame: (id: number, frame: string) => void
    let connections = 0
    let submits = 0
    const bridge: DaemonBridge = {
      check: async () => ({ state: 'answering' }),
      connect: async () => ++connections,
      send: (to, sent) => {
        const m = JSON.parse(sent) as { id: number; method: string }
        if (m.method === 'session.submit') submits++
        const reply =
          m.method === 'daemon.hello'
            ? { result: { protocol: 1, daemon: { version: '0.4.0', device: 'mac' }, capabilities: [], grants: ['*'] } }
            : { error: { code: -32000, message: 'Send it again.', data: { code: 'not_permitted', reasonCode: 'caller_unknown' } } }
        queueMicrotask(() => frame(to, JSON.stringify({ jsonrpc: '2.0', id: m.id, ...reply })))
      },
      close: () => {},
      onFrame: (l) => (frame = l),
      onClosed: () => {},
    }
    const clients: OmniClient[] = []
    const c = keepConnected(bridge, (client) => client && clients.push(client))
    await vi.advanceTimersByTimeAsync(10)
    const refused = clients[0]!.call('session.submit', { sessionId: 's', clientMsgId: 'm', input: { content: [] } }).catch((e: unknown) => e)
    await vi.advanceTimersByTimeAsync(5000)
    expect(await refused).toMatchObject({ message: 'Send it again.' })
    expect(connections).toBe(2)
    expect(clients).toHaveLength(2)
    expect(submits).toBe(1)
    c.stop()
  })
})

describe('the version words', () => {
  it('names both copies and which is older', async () => {
    const { versionWords } = await import('./DaemonVersions')
    expect(versionWords(status())).toMatchObject({ versions: 'This app is omni 0.4.0. The background helper is omni 0.3.0, started outside this app.', offer: 'restart' })
    expect(versionWords(status({}, { version: '0.5.0', order: 'newer' }))).toMatchObject({ offer: 'update' })
    expect(versionWords(status({}, { version: '0.4.0', order: 'same', ours: true })).standing).toBe('They match.')
  })
  it('shows the wait for a restart, and offers none while it waits', async () => {
    const { versionWords } = await import('./DaemonVersions')
    const w = versionWords(status({ outcome: { kind: 'waiting', from: '0.3.0', busy: ['1 background task is unfinished'] } }))
    expect(w.standing).toContain('once this is done: 1 background task is unfinished')
    expect(w.offer).toBeUndefined()
  })
})
