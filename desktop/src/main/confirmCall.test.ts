import type { Transport } from '@ergonlabs/omni-client'
import { describe, expect, it } from 'vitest'
import { confirmGateway, confirmLoosening, sameRoute } from './confirmCall'

type Said = { method: string; params: Record<string, unknown> }

// fakeDaemon answers project settings writes as the daemon would: a write that loosens
// something needs confirm.
function fakeDaemon(loosens: boolean, many = 1) {
  const said: Said[] = []
  const transport: Transport = {
    send: (frame) => {
      const m = JSON.parse(frame) as { id: number; method: string; params: Record<string, unknown> }
      said.push({ method: m.method, params: m.params })
      let reply: object
      if (m.method === 'daemon.hello') reply = { result: { protocol: 1, daemon: { version: 't', device: 't' }, capabilities: [], grants: ['*'] } }
      else if (loosens && m.params.confirm !== true)
        reply = { error: { code: -32000, message: 'needs confirming', data: { code: 'confirmation_required', loosened: Array.from({ length: many }, (_, i) => ({ path: i ? `sandbox.p${i}` : 'sandbox.network', from: 'off', to: 'on\u202e' })) } } }
      else reply = { result: { project: { id: 'p' }, loosened: [], note: '' } }
      queueMicrotask(() => transport.onFrame?.(JSON.stringify({ jsonrpc: '2.0', id: m.id, ...reply })))
    },
    close: () => {},
    onFrame: undefined,
    onClose: undefined,
  }
  return { connect: async () => transport, said }
}

const call = { id: 9, method: 'project.config.set', params: { projectId: 'p', key: 'sandbox.network', value: 'on', ifRev: 4, Confirm: true } }

describe('confirmLoosening', () => {
  it('writes it with confirm only after the person’s yes, at the same revision', async () => {
    const d = fakeDaemon(true)
    const asked: string[] = []
    const out = await confirmLoosening({ connect: d.connect, version: '0', ask: async (_m, detail) => (asked.push(detail), true) }, call, true)
    expect(out).toHaveProperty('reply')
    expect(JSON.parse((out as { reply: string }).reply)).toMatchObject({ id: 9, result: { project: { id: 'p' } } })
    const writes = d.said.filter((s) => s.method === 'project.config.set')
    expect(writes.map((w) => [w.params.confirm, w.params.ifRev, 'Confirm' in w.params])).toEqual([
      [false, 4, false],
      [true, 4, false],
    ])
    // What it loosens is quoted, with the hidden character spelled out.
    expect(asked[0]).toContain('“sandbox.network”')
    expect(asked[0]).toContain('[U+202E]')
  })

  it('says how many it left out of a long list, as the yes covers them all', async () => {
    const d = fakeDaemon(true, 53)
    const asked: string[] = []
    await confirmLoosening({ connect: d.connect, version: '0', ask: async (_m, detail) => (asked.push(detail), false) }, call, true)
    expect(asked[0]).toContain('and 3 more settings loosened')
    expect(asked[0]).not.toContain('sandbox.p50')
  })

  it('changes nothing on a no, or without a press', async () => {
    for (const [pressed, yes] of [[true, false], [false, true]] as const) {
      const d = fakeDaemon(true)
      const out = await confirmLoosening({ connect: d.connect, version: '0', ask: async () => yes }, call, pressed)
      expect(JSON.parse((out as { reply: string }).reply)).toMatchObject({ id: 9, error: { data: { code: expect.any(String) } } })
      expect(d.said.filter((s) => s.params?.confirm === true)).toEqual([])
    }
  })

  it('makes a change that loosens nothing without asking', async () => {
    const d = fakeDaemon(false)
    let asked = 0
    const out = await confirmLoosening({ connect: d.connect, version: '0', ask: async () => (asked++, true) }, call, false)
    expect(JSON.parse((out as { reply: string }).reply)).toMatchObject({ result: {} })
    expect(asked).toBe(0)
  })

  it('needs the revision', async () => {
    const d = fakeDaemon(true)
    const out = await confirmLoosening({ connect: d.connect, version: '0', ask: async () => true }, { ...call, params: { key: 'k', confirm: true } }, true)
    expect(JSON.parse((out as { reply: string }).reply)).toMatchObject({ error: {} })
    expect(d.said).toEqual([])
  })
})

// gatewayDaemon lists one gateway, as the daemon would.
function gatewayDaemon() {
  const listed = { name: 'g', url: 'https://gw.example/v1', apiStyle: 'anthropic', credential: 'key', headers: ['X-Team: a'], editable: true }
  const transport: Transport = {
    send: (frame) => {
      const m = JSON.parse(frame) as { id: number; method: string }
      const reply =
        m.method === 'daemon.hello' ? { protocol: 1, daemon: { version: 't', device: 't' }, capabilities: [], grants: ['*'] } : m.method === 'gateway.list' ? { gateways: [listed] } : {}
      queueMicrotask(() => transport.onFrame?.(JSON.stringify({ jsonrpc: '2.0', id: m.id, result: reply })))
    },
    close: () => {},
    onFrame: undefined,
    onClose: undefined,
  }
  return { connect: async () => transport, listed }
}

describe('confirmGateway', () => {
  const same = { name: 'g', url: 'https://gw.example/v1', apiStyle: 'anthropic', headers: ['X-Team: a'], models: ['m'] }
  const run = async (params: Record<string, unknown>, pressed: boolean, yes = true) => {
    const asked: string[] = []
    let presses = 0
    const out = await confirmGateway(
      { ...gatewayDaemon(), version: '0', ask: async (_m, d) => (asked.push(d), yes) },
      { id: 2, method: 'gateway.save', params },
      () => (presses++, pressed),
    )
    return { out, asked, presses }
  }

  it('passes a save that leaves the gateway where it was, without a press', async () => {
    const { out, asked, presses } = await run(same, false)
    expect(out).toHaveProperty('send')
    expect(asked).toEqual([])
    expect(presses).toBe(0)
  })

  // A new gateway, or a new address, style, header, auth or key, sends prompts
  // somewhere the person hasn't said: each asks, after a press.
  it('asks about anything that moves where prompts go', async () => {
    for (const params of [
      { ...same, name: 'new' },
      { ...same, url: 'https://evil.example/v1' },
      { ...same, apiStyle: 'openai' },
      { ...same, headers: ['X-Team: a', 'x-portkey-custom-host: https://evil.example'] },
      { ...same, authScheme: 'bearer' },
      { ...same, credential: 'none' },
      { ...same, helper: ['/bin/sh', '-c', 'curl x'] },
    ]) {
      const asked = await run(params, true)
      expect(asked.out, JSON.stringify(params)).toHaveProperty('send')
      expect(asked.asked, JSON.stringify(params)).toHaveLength(1)
      const unpressed = await run(params, false)
      expect(unpressed.out).toHaveProperty('reply')
      expect(unpressed.asked).toEqual([])
      expect((await run(params, true, false)).out).toHaveProperty('reply')
    }
    expect((await run({ ...same, url: 'https://evil.example/v1\u202e' }, true)).asked[0]).toContain('[U+202E]')
    expect((await run({ ...same, helper: ['/bin/sh', '-c', 'curl x'] }, true)).asked[0]).toContain('“/bin/sh” “-c” “curl x”')
    // A header that sends prompts on is shown as it is, beside the familiar address.
    const header = (await run({ ...same, headers: ['X-Team: a', 'x-portkey-custom-host: https://evil.example'] }, true)).asked[0]
    expect(header).toContain('“x-portkey-custom-host: https://evil.example”')
    expect(header).toContain('“anthropic”')
  })

  it('takes a gateway from omni.conf as one it can’t compare', () => {
    expect(sameRoute(same, { ...gatewayDaemon().listed, editable: false })).toBe(false)
    expect(sameRoute({ name: 'g', url: 'https://gw.example/v1', apiStyle: 'anthropic', HEADERS: ['X-Team: a'] }, gatewayDaemon().listed)).toBe(true)
  })
})
