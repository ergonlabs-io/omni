import { describe, expect, it } from 'vitest'
import type { ModelAgent, ModelListResult } from '@ergonlabs/omni-client'
import { agentState, groups, heldLine, listLine, runsHere } from './models'

const list: ModelListResult = {
  locked: false,
  backend: 'acme',
  models: [
    { model: 'claude-a', provider: 'anthropic', default: false, listed: true, state: 'ready' },
    { model: 'gw-1', backend: 'acme', provider: 'acme', default: true, listed: true, state: 'ready' },
    { model: 'typed', backend: 'local', provider: 'local', default: false, listed: false, state: 'ready' },
    { model: 'odd', provider: 'nowhere', default: false, listed: false, state: 'unusable' },
  ],
  providers: [
    { name: 'anthropic', kind: 'family', label: 'Anthropic', state: 'ready', list: 'listed', listedAt: '2026-11-04T10:00:00Z' },
    { name: 'openai', kind: 'family', label: 'OpenAI', state: 'held', list: 'config', reasonCode: 'held', problem: 'held words' },
    { name: 'acme', kind: 'gateway', label: 'acme', state: 'ready', list: 'stale', reasonCode: 'bad_key', problem: 'acme refused the key.', listedAt: '2026-11-03T10:00:00Z' },
    { name: 'local', kind: 'backend', label: 'local', state: 'ready', list: 'config', reasonCode: 'not_refreshed' },
  ],
  agents: [{ agent: 'claude', label: 'Claude Code', state: 'signed_in', ready: true, login: 'claude auth login' }],
}

describe('model picker', () => {
  it('groups models by provider, in the daemon’s order, and leaves out empty ones', () => {
    const got = groups(list)
    expect(got.map((g) => g.label)).toEqual(['Anthropic', 'acme · may be out of date', 'local · from config', 'Other'])
    expect(got[1]?.models.map((m) => m.model)).toEqual(['gw-1'])
  })

  it('offers a new session only what new sessions run on', () => {
    expect(groups(list, runsHere(list)).flatMap((g) => g.models.map((m) => m.model))).toEqual(['gw-1'])
  })

  it('says why a list isn’t fresh, and says the hold once', () => {
    const lines = (list.providers ?? []).map(listLine)
    expect(lines[0]).toBeUndefined()
    expect(lines[1]).toBeUndefined()
    expect(lines[2]).toMatch(/^acme: acme refused the key\. Listed /)
    expect(lines[3]).toMatch(/hasn’t shared its models/)
    expect(heldLine(list)).toMatch(/OpenAI/)
    expect(heldLine({ ...list, providers: [] })).toBeUndefined()
  })

  it('puts an agent’s state in words', () => {
    const claude: ModelAgent = { agent: 'claude', label: 'Claude Code', state: 'signed_in', ready: true, login: 'claude auth login' }
    expect(agentState(claude)).toBe('Ready')
    expect(agentState({ ...claude, state: 'mystery' })).toMatch(/Didn’t say/)
  })
})

describe('a provider’s models', () => {
  it('are sorted by name, numbers as numbers', () => {
    const list = {
      providers: [{ name: 'or', label: 'openrouter', list: 'listed' }],
      models: ['z/last', 'qwen/qwen-10', 'qwen/qwen-9', 'deepseek/v4'].map((model) => ({ model, provider: 'or' })),
    } as unknown as Parameters<typeof groups>[0]
    expect(groups(list)[0]?.models.map((m) => m.model)).toEqual(['deepseek/v4', 'qwen/qwen-9', 'qwen/qwen-10', 'z/last'])
  })
})
