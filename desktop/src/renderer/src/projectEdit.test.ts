import { RpcError, type ProjectConfigResult } from '@ergonlabs/omni-client'
import { describe, expect, it } from 'vitest'
import { fakeProjectConfig } from '../../fixtures/projectConfig'
import { allowedWords, attempt, current, dirty, GROUPS, initial, inheritedLine, load, namesUnder, nameKey, problemOf, SCALAR_KEYS, toml, unshow, type Field } from './projectEdit'

const ref = { projectId: 'prj_1' }
const field = (key: string): Field => GROUPS.flatMap((g) => g.fields).find((f) => f.key === key) as Field

describe('the keys offered', () => {
  it('cover model, budget, permissions, sandbox, skills, bridge and nudge, and every scalar key the daemon lists for a project', () => {
    const daemon = ['mode', 'bridge', 'nudge', 'policy', 'read_only', 'sandbox.network', 'sandbox.writable', 'sandbox.env.inherit', 'sandbox.env.exclude', 'schedule.time_zone', 'schedule.on_missed', 'schedule.expires_in', 'schedule.max_tokens_per_firing', 'schedule.max_tokens_total', 'native.model', 'native.backend', 'native.subagent_model', 'native.max_depth', 'native.tree_max_tokens', 'native.tree_max_minutes', 'native.tree_max_tasks', 'native.max_steps', 'native.compact_at_percent', 'native.max_skills', 'native.max_skill_bytes', 'budget.session_max_tokens', 'budget.session_max_dollars', 'budget.day_max_tokens', 'budget.day_max_dollars', 'budget.session_max_minutes']
    expect(daemon.filter((k) => !SCALAR_KEYS.has(k))).toEqual([])
    expect([...SCALAR_KEYS].filter((k) => !daemon.includes(k))).toEqual([])
  })

  it('offers none of the keys that stay global', () => {
    for (const k of ['backends', 'native.max_inflight', 'budget.message_max_hops', 'audit.enabled', 'sessions.retention_days', 'native.allow_real_credentials']) expect(SCALAR_KEYS.has(k)).toBe(false)
  })
})

describe('saying a value to the daemon', () => {
  it('writes TOML', () => {
    expect(toml({ kind: 'text' }, ' claude-opus-5 ')).toBe('"claude-opus-5"')
    expect(toml({ kind: 'text' }, 'say "hi"')).toBe('"say \\"hi\\""')
    expect(toml({ kind: 'bool' }, 'true')).toBe('true')
    expect(toml({ kind: 'lines' }, 'vendor\n\n  docs  \n')).toBe('["vendor","docs"]')
    expect(toml({ kind: 'list' }, 'HOME, PATH,')).toBe('["HOME","PATH"]')
  })

  it('sends a number as typed, so it is the daemon that says it is not one', () => {
    expect(toml({ kind: 'int' }, ' 12 ')).toBe('12')
    expect(toml({ kind: 'number' }, 'lots')).toBe('lots')
  })

  it('round trips a quoted printed value', () => {
    expect(unshow('"claude-sonnet-5"')).toBe('claude-sonnet-5')
    expect(unshow('200')).toBe('200')
    expect(unshow('"a\\"b"')).toBe('a"b')
  })
})

describe('what a field starts with', () => {
  const res = async () => {
    const api = fakeProjectConfig('native.model = "claude-opus-5"\nbridge = true\nread_only = ["vendor", "docs"]\n')
    return load(await api.get(ref))
  }

  it('is the project’s own value when it has one, with its layer', async () => {
    const l = await res()
    const c = current(l, 'native.model')
    expect(c.layer).toBe('project')
    expect(c.inProject).toBe(true)
    expect(initial(field('native.model'), c)).toBe('claude-opus-5')
    expect(initial(field('bridge'), current(l, 'bridge'))).toBe('true')
    expect(initial(field('read_only'), current(l, 'read_only'))).toBe('vendor\ndocs')
  })

  it('is the inherited value, with the layer it came from, when the project says nothing', async () => {
    const l = await res()
    const c = current(l, 'native.max_steps')
    expect(c.layer).toBe('builtin')
    expect(c.inProject).toBe(false)
    expect(initial(field('native.max_steps'), c)).toBe('200')
    expect(inheritedLine(field('native.max_steps'), c)).toBe('200')
  })

  it('names a key nothing sets as the built-in default', async () => {
    const none = current(load(await fakeProjectConfig().get(ref)), 'nudge')
    expect(none.layer).toBe('builtin')
    expect(none.inProject).toBe(false)
    expect(initial(field('nudge'), none)).toBe('false')
  })

  it('starts an unset bridge on without making a project override', async () => {
    const c = current(load(await fakeProjectConfig().get(ref)), 'bridge')
    expect(c).toMatchObject({ layer: 'builtin', inProject: false })
    expect(initial(field('bridge'), c)).toBe('true')
    expect(dirty(field('bridge'), c, 'true')).toBe(false)
    expect(dirty(field('bridge'), c, 'false')).toBe(true)
  })

  it('keeps an explicit bridge off in the project or an inherited layer', async () => {
    const c = current(load(await fakeProjectConfig('bridge = false\n').get(ref)), 'bridge')
    expect(initial(field('bridge'), c)).toBe('false')
    expect(initial(field('bridge'), { key: 'bridge', layer: 'global', shown: 'false', inProject: false, unread: false })).toBe('false')
    expect(initial(field('bridge'), { key: 'bridge', layer: 'global', shown: 'true', inProject: false, unread: false })).toBe('true')
  })

  it('is not dirty until it changes', async () => {
    const l = await res()
    const c = current(l, 'native.model')
    expect(dirty(field('native.model'), c, 'claude-opus-5')).toBe(false)
    expect(dirty(field('native.model'), c, 'claude-sonnet-5')).toBe(true)
  })

  it('marks a key the project writes in a form this app cannot read', () => {
    const res: ProjectConfigResult = { project: {} as never, settings: 'native.model = { a = 1 }\n', rev: 1, entries: [], tightened: [], keys: [], note: '' }
    const c = current(load(res), 'native.model')
    expect(c.unread).toBe(true)
    expect(c.inProject).toBe(true)
  })
})

describe('tables with a name', () => {
  it('finds the servers and models the entries name, and quotes a name with a dot', () => {
    const keys = ['mcp.github.enabled', 'mcp.github.tool_timeout', 'mcp.my.server.enabled_tools', 'models.claude-*.context_window', 'native.model']
    expect(namesUnder('mcp', keys)).toEqual(['github', 'my.server'])
    expect(namesUnder('models', keys)).toEqual(['claude-*'])
    expect(nameKey('github')).toBe('github')
    expect(nameKey('my.server')).toBe('"my.server"')
  })
})

describe('what the daemon answers', () => {
  it('reads a refusal that names the key, and a confirmation with what it loosens', () => {
    const refused = new RpcError(-32000, 'project settings refused: unknown config key "native.modle"', { code: 'invalid_params' })
    expect(problemOf(refused)).toMatchObject({ code: 'invalid_params', message: expect.stringContaining('native.modle') })
    const asked = new RpcError(-32000, 'needs confirming', { code: 'confirmation_required', loosened: [{ path: 'bridge', from: 'false', to: 'true' }] })
    expect(problemOf(asked).loosened).toEqual([{ path: 'bridge', from: 'false', to: 'true' }])
  })

  it('takes a thing that is not an error', () => {
    expect(problemOf('plain').message).toBe('plain')
  })
})

describe('writing', () => {
  it('shows the daemon’s validation error and changes nothing', async () => {
    const api = fakeProjectConfig()
    const out = await attempt((c) => api.set(ref, 'native.modle', '"x"', api.rev(), c), false)
    expect(out).toMatchObject({ done: false, problem: { message: expect.stringContaining('did you mean') } })
    expect(api.rev()).toBe(0)
    expect(api.text()).toBe('')
  })

  it('asks before a loosening and writes nothing until it is told to confirm', async () => {
    const api = fakeProjectConfig()
    const sent: boolean[] = []
    const write = (c: boolean) => {
      sent.push(c)
      return api.set(ref, 'bridge', 'true', api.rev(), c)
    }
    const first = await attempt(write, false)
    expect(first).toEqual({ done: false, ask: [{ path: 'bridge', from: 'false', to: 'true' }] })
    expect(api.text()).toBe('')
    const second = await attempt(write, true)
    expect(second).toMatchObject({ done: true, loosened: [{ path: 'bridge' }] })
    expect(sent).toEqual([false, true])
    expect(api.text()).toBe('bridge = true\n')
  })

  it('writes what does not loosen without asking', async () => {
    const api = fakeProjectConfig()
    expect(await attempt((c) => api.set(ref, 'budget.session_max_dollars', '3', api.rev(), c), false)).toMatchObject({ done: true, loosened: [] })
    expect(api.text()).toBe('budget.session_max_dollars = 3\n')
  })

  it('asks when a cap is raised, and not when it is lowered', async () => {
    const api = fakeProjectConfig('budget.session_max_dollars = 5\n')
    expect(await attempt((c) => api.set(ref, 'budget.session_max_dollars', '50', api.rev(), c), false)).toMatchObject({ done: false, ask: [{ path: 'budget.session_max_dollars', from: '5', to: '50' }] })
    expect(await attempt((c) => api.set(ref, 'budget.session_max_dollars', '2', api.rev(), c), false)).toMatchObject({ done: true })
  })

  it('says the settings are stale, rather than writing over a change', async () => {
    const api = fakeProjectConfig()
    const out = await attempt((c) => api.set(ref, 'nudge', 'true', 7, c), false)
    expect(out).toMatchObject({ done: false, stale: true })
    expect(api.text()).toBe('')
  })

  it('resets a value to inherited', async () => {
    const api = fakeProjectConfig('native.model = "x"\n')
    await attempt((c) => api.unset(ref, 'native.model', api.rev(), c), false)
    expect(api.text()).toBe('')
    expect(current(load(await api.get(ref)), 'native.model').layer).toBe('global')
  })

  it('logs each change, with what it loosened', async () => {
    const api = fakeProjectConfig()
    await attempt((c) => api.set(ref, 'bridge', 'true', api.rev(), c), true)
    const log = await api.history(ref)
    expect(log.at(-1)).toMatchObject({ method: 'project.config.set', loosened: [{ path: 'bridge' }], confirmed: true })
  })
})

describe('saying what a loosening allows', () => {
  it('uses plain words for what the daemon lists, and falls back to its own line', () => {
    expect(allowedWords({ path: 'bridge', from: 'false', to: 'true' })).toMatch(/bridge/)
    expect(allowedWords({ path: 'sandbox.network', from: 'false', to: 'true' })).toMatch(/network/)
    expect(allowedWords({ path: 'sandbox.writable', from: '-', to: '/tmp/x' })).toContain('/tmp/x')
    expect(allowedWords({ path: 'read_only', from: 'vendor', to: '-' })).toContain('vendor')
    expect(allowedWords({ path: 'budget.session_max_dollars', from: '5', to: 'none' })).toMatch(/no limit/)
    expect(allowedWords({ path: 'mcp.github.enabled', from: 'false', to: 'true' })).toContain('github')
    expect(allowedWords({ path: 'something.new', from: 'a', to: 'b' })).toBe('something.new: a → b')
  })
})
