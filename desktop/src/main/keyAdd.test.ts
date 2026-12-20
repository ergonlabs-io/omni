import type { Transport } from '@ergonlabs/omni-client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { addKey, checked, scrub, setGatewayKey } from './keyAdd'

// A fake key, the only kind these tests use. Nothing here touches a keychain.
const KEY = 'sk-test-c519-0000000000000000000000000000'

type Said = { method: string; params: Record<string, unknown> }

// fakeDaemon answers hello and key.add on a transport, and keeps every frame it got.
function fakeDaemon(answer: (said: Said) => { result?: unknown; error?: { code: number; message: string; data?: unknown } }) {
  const frames: string[] = []
  const sent: string[] = []
  let closed = false
  const transport: Transport = {
    send: (frame) => {
      frames.push(frame)
      const m = JSON.parse(frame) as { id: number; method: string; params: Record<string, unknown> }
      const reply =
        m.method === 'daemon.hello'
          ? { result: { protocol: 1, daemon: { version: 'test', device: 'test' }, capabilities: [], grants: ['*'] } }
          : answer({ method: m.method, params: m.params })
      const out = JSON.stringify({ jsonrpc: '2.0', id: m.id, ...reply })
      sent.push(out)
      queueMicrotask(() => transport.onFrame?.(out))
    },
    close: () => {
      closed = true
    },
    onFrame: undefined,
    onClose: undefined,
  }
  return { connect: async () => transport, frames, sent, closed: () => closed }
}

const budget = { limits: { dayMaxDollars: 0 }, lines: ['No daily spend cap.'] }
const added = (p: Record<string, unknown>) => ({
  result: { key: { provider: p.provider, added: true, allProjects: !!p.allProjects, projects: ((p.projects as string[]) ?? []).map((id) => ({ id })) }, first: true, budget },
})

// Everything this process prints, so a test can say the key isn't in any of it.
let printed: string[]
beforeEach(() => {
  printed = []
  for (const level of ['log', 'info', 'warn', 'error', 'debug'] as const) {
    vi.spyOn(console, level).mockImplementation((...args: unknown[]) => void printed.push(args.map(String).join(' ')))
  }
  vi.spyOn(process.stdout, 'write').mockImplementation((chunk: string | Uint8Array) => (printed.push(String(chunk)), true))
  vi.spyOn(process.stderr, 'write').mockImplementation((chunk: string | Uint8Array) => (printed.push(String(chunk)), true))
})
afterEach(() => vi.restoreAllMocks())

describe('addKey', () => {
  it('sends the key in key.add alone, and answers without it', async () => {
    const d = fakeDaemon((s) => (s.method === 'key.add' ? added(s.params) : { error: { code: -32601, message: 'no' } }))
    const answer = await addKey(d.connect, { provider: 'anthropic', key: KEY, projects: ['prj_1'] })

    expect(answer.ok).toBe(true)
    if (answer.ok) expect(answer.result.key).toMatchObject({ provider: 'anthropic', added: true, projects: [{ id: 'prj_1' }] })
    expect(JSON.stringify(answer)).not.toContain(KEY)
    // The key went out once, in key.add, and in nothing else.
    const holding = d.frames.filter((f) => f.includes(KEY))
    expect(holding).toHaveLength(1)
    expect(JSON.parse(holding[0] as string)).toMatchObject({ method: 'key.add', params: { provider: 'anthropic', key: KEY, projects: ['prj_1'] } })
    expect(d.closed()).toBe(true)
    expect(printed.join('\n')).not.toContain(KEY)
  })

  it('asks for every project when told to', async () => {
    const d = fakeDaemon((s) => added(s.params))
    await addKey(d.connect, { provider: 'openai', key: KEY, allProjects: true, projects: ['prj_1'] })
    const sent = JSON.parse(d.frames.find((f) => f.includes('key.add')) as string)
    expect(sent.params.allProjects).toBe(true)
    expect(sent.params.projects).toBeUndefined()
  })

  it('takes the key out of a refusal that quotes it', async () => {
    const d = fakeDaemon(() => ({ error: { code: -32602, message: `that isn't an Anthropic key: ${KEY}`, data: { code: 'bad_setting' } } }))
    const answer = await addKey(d.connect, { provider: 'anthropic', key: KEY, projects: ['prj_1'] })
    expect(answer).toEqual({ ok: false, problem: "that isn't an Anthropic key: [key]", code: 'bad_setting' })
    expect(printed.join('\n')).not.toContain(KEY)
  })

  it('drops an answer that holds the key', async () => {
    const d = fakeDaemon((s) => ({ result: { ...added(s.params).result, key: { provider: 'anthropic', added: true, allProjects: false, projects: [{ id: KEY }] } } }))
    const answer = await addKey(d.connect, { provider: 'anthropic', key: KEY, projects: ['prj_1'] })
    expect(answer.ok).toBe(false)
    expect(JSON.stringify(answer)).not.toContain(KEY)
  })

  it('keeps only the fields an answer has', async () => {
    const d = fakeDaemon((s) => ({ result: { ...added(s.params).result, extra: 'anything' } }))
    const answer = await addKey(d.connect, { provider: 'anthropic', key: KEY, projects: ['prj_1'] })
    expect(answer.ok && Object.keys(answer.result).sort()).toEqual(['budget', 'first', 'key'])
  })

  it('says why when the daemon isn’t there, without the key', async () => {
    const answer = await addKey(async () => Promise.reject(new Error(`connect ENOENT /tmp/x ${KEY}`)), { provider: 'anthropic', key: KEY, projects: ['prj_1'] })
    expect(answer.ok).toBe(false)
    expect(JSON.stringify(answer)).not.toContain(KEY)
  })

  it.each([
    [undefined, 'Nothing to add.'],
    [{ provider: 'anthropic', key: '   ', projects: ['p'] }, 'Type or paste the key.'],
    [{ provider: 'Anthropic!', key: KEY, projects: ['p'] }, 'Choose a provider.'],
    [{ provider: 'anthropic', key: KEY }, 'Choose this project or every project.'],
    [{ provider: 'anthropic', key: KEY, projects: [] }, 'Choose this project or every project.'],
    [{ provider: 'anthropic', key: KEY, projects: [3] }, 'Choose this project or every project.'],
    [{ provider: 'anthropic', key: 'x'.repeat(5000), projects: ['p'] }, 'That’s too long to be a key.'],
  ])('refuses %j before anything is sent', async (input, why) => {
    const d = fakeDaemon(() => ({ result: {} }))
    expect(await addKey(d.connect, input)).toEqual({ ok: false, problem: why })
    expect(d.frames).toHaveLength(0)
  })
})

describe('setGatewayKey', () => {
  it('sends the key in gateway.setKey alone, and answers without it', async () => {
    const d = fakeDaemon((s) => (s.method === 'gateway.setKey' ? { result: {} } : { error: { code: -32601, message: 'no' } }))
    expect(await setGatewayKey(d.connect, { name: 'openrouter', key: KEY })).toEqual({ ok: true })
    const holding = d.frames.filter((f) => f.includes(KEY))
    expect(holding).toHaveLength(1)
    expect(JSON.parse(holding[0] as string)).toMatchObject({ method: 'gateway.setKey', params: { name: 'openrouter', key: KEY } })
    expect(d.closed()).toBe(true)
  })

  it('takes the key out of a refusal that quotes it', async () => {
    const d = fakeDaemon(() => ({ error: { code: -32000, message: `bad key ${KEY}`, data: { code: 'invalid' } } }))
    const answer = await setGatewayKey(d.connect, { name: 'openrouter', key: KEY })
    expect(answer).toMatchObject({ ok: false, code: 'invalid' })
    expect(JSON.stringify(answer)).not.toContain(KEY)
  })

  it('sends nothing without a gateway and a key', async () => {
    const d = fakeDaemon(() => ({ result: {} }))
    expect(await setGatewayKey(d.connect, { name: '', key: KEY })).toMatchObject({ ok: false })
    expect(await setGatewayKey(d.connect, { name: 'g', key: ' ' })).toMatchObject({ ok: false })
    expect(d.frames).toHaveLength(0)
  })
})

describe('checked and scrub', () => {
  it('trims the key and keeps the scope', () => {
    expect(checked({ provider: 'openai', key: `  ${KEY}\n`, projects: ['prj_2'] })).toEqual({ provider: 'openai', key: KEY, allProjects: undefined, projects: ['prj_2'] })
  })
  it('replaces every copy', () => {
    expect(scrub(`${KEY} and ${KEY}`, KEY)).toBe('[key] and [key]')
  })
})
