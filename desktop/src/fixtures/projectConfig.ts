// A project's settings as a stand-in daemon keeps them, for the fixture app and the tests. It
// answers like project.config.* does: a value with its layer, a refusal that names the key,
// confirmation_required with what would loosen, settings_changed for a stale revision. It is
// deliberately small, and it is not the rule: the contract test runs the real one.
import { RpcError, type Change, type Loosening, type Project, type ProjectConfigEntry } from '@ergonlabs/omni-client'
import type { ProjectConfigApi } from '../renderer/src/projectEdit'
import { projects } from './app'

export const APPLIES = 'Changes apply when a session next starts.'

const inherited: ProjectConfigEntry[] = [
  { key: 'mode', value: '"off"', layer: 'builtin', source: '(built-in default)' },
  { key: 'native.model', value: '"claude-sonnet-5"', layer: 'global', source: '/Users/v/.omni/omni.conf:4' },
  { key: 'native.max_steps', value: '200', layer: 'builtin', source: '(built-in default)' },
  { key: 'native.max_depth', value: '2', layer: 'builtin', source: '(built-in default)' },
  { key: 'budget.session_max_dollars', value: '10', layer: 'global', source: '/Users/v/.omni/omni.conf:9' },
  { key: 'read_only', value: 'build', layer: 'repo', source: '/Users/v/shop/.omni.conf:2' },
]

const KNOWN = ['mode', 'bridge', 'nudge', 'policy', 'read_only', 'sandbox.network', 'sandbox.writable', 'sandbox.env.inherit', 'sandbox.env.exclude', 'native.model', 'native.backend', 'native.subagent_model', 'native.max_steps', 'native.max_depth', 'native.max_skills', 'native.max_skill_bytes', 'native.compact_at_percent', 'native.tree_max_tokens', 'native.tree_max_minutes', 'native.tree_max_tasks', 'budget.session_max_dollars', 'budget.session_max_tokens', 'budget.session_max_minutes', 'budget.day_max_dollars', 'budget.day_max_tokens', 'schedule.time_zone', 'schedule.on_missed', 'schedule.expires_in', 'schedule.max_tokens_per_firing', 'schedule.max_tokens_total']
const parseLines = (text: string) => {
  const out = new Map<string, string>()
  for (const line of text.split('\n')) {
    const [k = '', ...v] = line.split(' = ')
    if (k.trim() && v.length) out.set(k.trim(), v.join(' = ').trim())
  }
  return out
}
const known = (key: string) => KNOWN.includes(key) || /^(mcp|models)\.[^.]+\.[a-z_]+$/.test(key) || key.startsWith('sandbox.env.set.')

const fail = (code: string, text: string, loosened?: Loosening[]) => new RpcError(-32000, text, { code, loosened })

export type Fake = ProjectConfigApi & { text: () => string; rev: () => number }

// fakeProjectConfig starts with the settings text given, one `key = value` a line.
export function fakeProjectConfig(start = '', list: Project[] = projects): Fake {
  const values = parseLines(start)
  const first = list[0] as Project
  let rev = values.size ? 1 : 0
  const log: Change[] = values.size ? [{ atMs: Date.UTC(2026, 10, 3, 9, 30), by: 'omni', method: 'project.config.set', rev: 1, loosened: [], confirmed: false }] : []

  const text = () => [...values].map(([k, v]) => `${k} = ${v}`).join('\n') + (values.size ? '\n' : '')
  const record = (): Project => ({ ...first, settings: text(), settingsRev: rev })

  // What the daemon would call loosening, for the few keys the fake knows.
  const loosening = (key: string, now: string | undefined): Loosening[] => {
    const before = values.get(key)
    if ((key === 'bridge' || key === 'sandbox.network') && now === 'true' && before !== 'true') return [{ path: key, from: 'false', to: 'true' }]
    if (key === 'budget.session_max_dollars') {
      const was = Number(before ?? 10)
      const to = now === undefined ? 10 : Number(now)
      if (to > was) return [{ path: key, from: String(was), to: String(to) }]
    }
    return []
  }

  const write = async (method: string, ifRev: number, confirm: boolean, key: string | undefined, now: string | undefined): Promise<{ project: Project; loosened: Loosening[]; note: string }> => {
    if (ifRev !== rev) throw fail('settings_changed', `project: settings changed since they were read: at revision ${rev}, not ${ifRev}`)
    if (key !== undefined && !known(key)) throw fail('invalid_params', `project settings refused: project settings: unknown config key "${key}" (did you mean: native.model?)`)
    if (now !== undefined && key !== undefined && /^(native\.max_|budget\.)/.test(key) && Number.isNaN(Number(now))) throw fail('invalid_params', `project settings refused: ${key}: ${now} is not a number`)
    const loosened = key === undefined ? [] : loosening(key, now)
    if (loosened.length && !confirm) throw fail('confirmation_required', 'this change loosens what sessions in the project may do, and needs confirming', loosened)
    if (key !== undefined) {
      if (now === undefined) values.delete(key)
      else values.set(key, now)
    }
    rev++
    log.push({ atMs: Date.now(), by: 'omni-desktop', method, rev, loosened, confirmed: loosened.length > 0 })
    return { project: record(), loosened, note: APPLIES }
  }

  const entries = (): ProjectConfigEntry[] => {
    const own = new Set(values.keys())
    const shown = [...inherited.filter((e) => !own.has(e.key)), ...[...values].map(([key, value]): ProjectConfigEntry => ({ key, value: key === 'policy' ? `${(JSON.parse(value) as unknown[]).length} rules` : value, layer: 'project', source: `project settings of ${first.name} (${first.id})` }))]
    return shown.sort((a, b) => a.key.localeCompare(b.key))
  }

  const api: Fake = {
    text,
    rev: () => rev,
    projects: async () => list,
    get: async () => ({ project: record(), settings: text(), rev, entries: entries(), tightened: [], keys: KNOWN, note: APPLIES }),
    history: async () => log,
    set: (_ref, key, value, ifRev, confirm) => write('project.config.set', ifRev, confirm, key, value),
    unset: (_ref, key, ifRev, confirm) => write('project.config.unset', ifRev, confirm, key, undefined),
    replace: async (_ref, settings, ifRev, confirm) => {
      const next = parseLines(settings)
      const bad = [...next.keys()].find((k) => !known(k))
      if (bad) throw fail('invalid_params', `project settings refused: project settings: unknown config key "${bad}"`)
      const loosened = [...next].flatMap(([k, v]) => loosening(k, v))
      if (ifRev !== rev) throw fail('settings_changed', `project: settings changed since they were read: at revision ${rev}, not ${ifRev}`)
      if (loosened.length && !confirm) throw fail('confirmation_required', 'needs confirming', loosened)
      values.clear()
      for (const [k, v] of next) values.set(k, v)
      rev++
      log.push({ atMs: Date.now(), by: 'omni-desktop', method: 'project.config.replace', rev, loosened, confirmed: loosened.length > 0 })
      return { project: record(), loosened, note: APPLIES }
    },
  }
  return api
}
