// A project's settings, as this app edits them. The daemon owns every rule: which keys exist,
// what a value may be, which layer wins, and which changes loosen what a session may do. This
// file holds what the screen needs around that: the keys it offers, how to say a value to the
// daemon, and how to take an answer back. It never decides that something is safe. A write is
// always sent without `confirm` first, and `confirm` goes out only after the person has read
// what the daemon said the change loosens (§4.11 of docs/design.md).
import type { Change, Loosening, Project, ProjectConfigResult, ProjectConfigWriteResult } from '@ergonlabs/omni-client'
import { readToml, type Toml, type TomlValue } from './toml'

export type ProjectRef = { projectId: string }

// The calls this screen makes. Live.tsx wires them to project.config.*, the fixture app to
// a copy in memory.
export type ProjectConfigApi = {
  projects: () => Promise<Project[]>
  get: (ref: ProjectRef) => Promise<ProjectConfigResult>
  history: (ref: ProjectRef) => Promise<Change[]>
  set: (ref: ProjectRef, key: string, value: string, ifRev: number, confirm: boolean) => Promise<ProjectConfigWriteResult>
  unset: (ref: ProjectRef, key: string, ifRev: number, confirm: boolean) => Promise<ProjectConfigWriteResult>
  replace: (ref: ProjectRef, settings: string, ifRev: number, confirm: boolean) => Promise<ProjectConfigWriteResult>
}

export type Kind = 'text' | 'int' | 'number' | 'bool' | 'list' | 'lines' | 'choice'

export type Field = {
  key: string
  label: string
  note?: string
  kind: Kind
  choices?: { value: string; label: string }[]
  placeholder?: string
  defaultOn?: boolean
}

export type Group = { id: string; title: string; note?: string; fields: Field[] }

const f = (key: string, label: string, kind: Kind, note?: string, extra: Partial<Field> = {}): Field => ({ key, label, kind, note, ...extra })

// Every scalar key the daemon lists in `keys` for a project (config.ProjectSettingKeys), in
// the groups a person thinks in. The tables that take a name (mcp.<server>, models.<glob>,
// sandbox.env.set.<NAME>) are below, and route is edited as text.
export const GROUPS: Group[] = [
  {
    id: 'model',
    title: 'Model',
    note: 'What native sessions in this project run on.',
    fields: [
      f('native.model', 'Model', 'text', 'A model name omni knows, such as claude-sonnet-5.'),
      f('native.backend', 'Backend', 'text', 'A backend your omni.conf declares. Backends themselves are set there.'),
      f('native.subagent_model', 'Model for child sessions', 'text'),
      f('mode', 'Interception', 'choice', 'For Claude Code and Codex run through omni.', {
        choices: [
          { value: 'off', label: 'Off' },
          { value: 'record', label: 'Record' },
        ],
      }),
    ],
  },
  {
    id: 'budget',
    title: 'Budget',
    note: 'Caps on what a session or a day may spend. A bigger cap, or none, asks first.',
    fields: [
      f('budget.session_max_dollars', 'Per session, dollars', 'number'),
      f('budget.session_max_tokens', 'Per session, tokens', 'int'),
      f('budget.session_max_minutes', 'Per session, minutes', 'int'),
      f('budget.day_max_dollars', 'Per day, dollars', 'number', 'Counted against every native session’s spending that day, as the global cap is.'),
      f('budget.day_max_tokens', 'Per day, tokens', 'int'),
    ],
  },
  {
    id: 'permissions',
    title: 'Permissions',
    note: 'A project can add rules and read-only paths. It can never take back what a tighter layer holds.',
    fields: [
      f('policy', 'Permission rules', 'lines', 'One rule a line, such as tool bash * ask. A rule that allows, or removing one that denies or asks, asks first.', { placeholder: 'tool bash * ask' }),
      f('read_only', 'Read-only paths', 'lines', 'Sessions may read these and not write them. Relative to each folder of the project, or absolute inside one.', { placeholder: 'vendor' }),
    ],
  },
  {
    id: 'sandbox',
    title: 'Sandbox',
    note: 'What commands in a native session can reach.',
    fields: [
      f('sandbox.network', 'Network for commands', 'bool', 'Turning it on asks first. A global omni.conf that says off keeps it off.'),
      f('sandbox.writable', 'Extra writable folders', 'lines', 'Absolute paths outside the project’s folders.', { placeholder: '/Users/me/scratch' }),
      f('sandbox.env.inherit', 'Environment passed through', 'list', 'Names of variables a command inherits.'),
      f('sandbox.env.exclude', 'Environment held back', 'list', 'Patterns of names a command never sees.'),
    ],
  },
  {
    id: 'skills',
    title: 'Skills',
    fields: [
      f('native.max_skills', 'Most skills a session loads', 'int'),
      f('native.max_skill_bytes', 'Most bytes in one skill', 'int'),
    ],
  },
  {
    id: 'sessions',
    title: 'Sessions and child sessions',
    fields: [
      f('native.max_steps', 'Most steps in a session', 'int'),
      f('native.compact_at_percent', 'Compact at, percent of context', 'int'),
      f('native.max_depth', 'Child sessions, how deep', 'int'),
      f('native.tree_max_tokens', 'Child sessions, tokens in all', 'int'),
      f('native.tree_max_minutes', 'Child sessions, minutes in all', 'int'),
      f('native.tree_max_tasks', 'Child sessions, how many', 'int'),
    ],
  },
  {
    id: 'bridge',
    title: 'Bridge and nudge',
    note: 'For Claude Code and Codex in the project. They keep the flags they were launched with until you relaunch them.',
    fields: [
      f('bridge', 'Bridge', 'bool', 'The same safe launch as --bridge. On by default for wrapped sessions. Turning it on asks first.', { defaultOn: true }),
      f('nudge', 'Nudge', 'bool'),
    ],
  },
  {
    id: 'schedule',
    title: 'Schedules',
    note: 'What a schedule made in the project starts with, where its own settings say nothing.',
    fields: [
      f('schedule.time_zone', 'Time zone', 'text', 'Such as Europe/London.'),
      f('schedule.on_missed', 'When a run was missed', 'choice', undefined, {
        choices: [
          { value: 'skip', label: 'Skip' },
          { value: 'run', label: 'Run' },
        ],
      }),
      f('schedule.expires_in', 'Expires after', 'text', 'Such as 720h.'),
      f('schedule.max_tokens_per_firing', 'Most tokens a firing', 'int'),
      f('schedule.max_tokens_total', 'Most tokens in all', 'int'),
    ],
  },
]

export const MCP_FIELDS = [
  f('enabled', 'On', 'bool', 'Turning a server back on asks first.'),
  f('enabled_tools', 'Only these tools', 'list', 'It can only get shorter than a tighter layer’s list.'),
  f('disabled_tools', 'Never these tools', 'list'),
  f('tool_timeout', 'Tool timeout', 'text', 'Such as 30s.'),
]
export const MODEL_FIELDS = [
  f('context_window', 'Context window', 'int'),
  f('max_output_tokens', 'Most output tokens', 'int'),
  f('reasoning_effort', 'Reasoning effort', 'text'),
]

export const SCALAR_KEYS = new Set(GROUPS.flatMap((g) => g.fields.map((x) => x.key)))

// Every table with a name in it, as the entries name them: mcp.github.enabled and so on.
export function namesUnder(prefix: 'mcp' | 'models', keys: Iterable<string>): string[] {
  const out = new Set<string>()
  for (const key of keys) {
    if (!key.startsWith(prefix + '.')) continue
    const rest = key.slice(prefix.length + 1)
    const known = prefix === 'mcp' ? MCP_FIELDS : MODEL_FIELDS
    const field = known.find((x) => rest.endsWith('.' + x.key))
    if (field) out.add(rest.slice(0, rest.length - field.key.length - 1))
  }
  return [...out].sort()
}

// A name in a key is quoted when it holds a dot, as TOML does it and the daemon reads it.
export const nameKey = (name: string) => (/^[A-Za-z0-9_-]+$/.test(name) ? name : JSON.stringify(name))

export const envNames = (keys: Iterable<string>) => [...keys].filter((k) => k.startsWith('sandbox.env.set.')).map((k) => k.slice('sandbox.env.set.'.length)).sort()

export const LAYERS: Record<string, string> = {
  builtin: 'Built-in default',
  global: 'Global',
  repo: 'Repo file',
  project: 'Project',
  env: 'Environment',
  command: 'Command line',
}

// What the screen holds of one key: what applies now, where it came from, and what the
// project itself says.
export type Current = {
  key: string
  // The daemon's own words for the effective value, or undefined if it lists none.
  shown?: string
  layer: string
  source?: string
  // Set in the project's own settings (so Reset to inherited has something to remove).
  inProject: boolean
  // What the project's own text holds, when this reader could make it out.
  own?: TomlValue
  // The project's text has this key in a form this app can't edit.
  unread: boolean
}

export type Loaded = { res: ProjectConfigResult; toml: Toml; byKey: Map<string, Current> }

export function load(res: ProjectConfigResult): Loaded {
  const toml = readToml(res.settings)
  const byKey = new Map<string, Current>()
  for (const e of res.entries ?? []) {
    byKey.set(e.key, { key: e.key, shown: e.value, layer: e.layer, source: e.source, inProject: e.layer === 'project', own: toml.values.get(e.key), unread: toml.unread.has(e.key) })
  }
  // A key the project holds that no entry lists (the daemon lists only what a session uses).
  for (const [key, own] of toml.values) {
    if (!byKey.has(key)) byKey.set(key, { key, layer: 'project', inProject: true, own, unread: false })
  }
  return { res, toml, byKey }
}

export function current(loaded: Loaded, key: string): Current {
  const c = loaded.byKey.get(key)
  if (c) return { ...c, inProject: c.inProject || loaded.toml.values.has(key) || loaded.toml.unread.has(key), own: c.own ?? loaded.toml.values.get(key), unread: c.unread || loaded.toml.unread.has(key) }
  const inText = loaded.toml.values.has(key) || loaded.toml.unread.has(key)
  return { key, layer: inText ? 'project' : 'builtin', inProject: inText, own: loaded.toml.values.get(key), unread: loaded.toml.unread.has(key) }
}

// unshow turns the daemon's printed value back into plain text: "x" to x.
export function unshow(shown: string): string {
  if (shown.startsWith('"') && shown.endsWith('"')) {
    try {
      const v: unknown = JSON.parse(shown)
      if (typeof v === 'string') return v
    } catch {
      // Not a quoted string after all.
    }
  }
  return shown
}

// The text a field starts with. A list or rules field starts from what the project holds
// (the daemon prints rules as a count, and a list with commas cannot be told apart), so a
// field whose own value could not be read starts empty and is read-only.
export function initial(field: Field, c: Current): string {
  if (field.kind === 'lines' || field.kind === 'list') {
    if (Array.isArray(c.own)) return c.own.map(String).join(field.kind === 'lines' ? '\n' : ', ')
    return ''
  }
  if (field.kind === 'bool') {
    const v = c.own ?? (c.shown !== undefined ? c.shown === 'true' : field.defaultOn)
    return v === true || v === 'true' ? 'true' : 'false'
  }
  if (c.own !== undefined && !Array.isArray(c.own)) return String(c.own)
  return c.shown !== undefined ? unshow(c.shown) : ''
}

// What a list field says it inherits, for the line under it: the daemon's printed value.
export function inheritedLine(field: Field, c: Current): string | undefined {
  if (c.inProject || c.shown === undefined) return undefined
  if (field.kind === 'bool') return c.shown === 'true' ? 'On' : 'Off'
  const text = unshow(c.shown)
  return text === '' ? 'None' : text
}

const split = (text: string) =>
  text
    .split(/\r?\n/)
    .map((s) => s.trim())
    .filter(Boolean)

// toml is the value as `project.config.set` takes it: TOML, as written after `key = `. A
// number goes as typed, so the daemon is the one that says it is not one.
export function toml(field: Pick<Field, 'kind'>, text: string): string {
  switch (field.kind) {
    case 'bool':
      return text === 'true' ? 'true' : 'false'
    case 'int':
    case 'number':
      return text.trim()
    case 'lines':
      return JSON.stringify(split(text))
    case 'list':
      return JSON.stringify(text.split(',').map((s) => s.trim()).filter(Boolean))
    default:
      return JSON.stringify(text.trim())
  }
}

export const dirty = (field: Field, c: Current, text: string) => text !== initial(field, c)

// An error from the daemon, as the screen shows it.
export type Problem = { code?: string; message: string; loosened?: Loosening[] }

type Rpc = { message?: unknown; code?: unknown; data?: { code?: unknown; loosened?: unknown } }

export function problemOf(e: unknown): Problem {
  const r = (e ?? {}) as Rpc
  const message = typeof r.message === 'string' ? r.message : String(e)
  const code = typeof r.code === 'string' ? r.code : typeof r.data?.code === 'string' ? r.data.code : undefined
  const loosened = Array.isArray(r.data?.loosened) ? (r.data.loosened as Loosening[]) : undefined
  return { code, message, loosened }
}

export type Outcome =
  | { done: true; loosened: Loosening[]; note: string; project: Project }
  | { done: false; ask: Loosening[] } // the daemon wants a yes, and has said what to ask
  | { done: false; stale: true; message: string } // settings_changed: read them again
  | { done: false; problem: Problem }

export type Write = (confirm: boolean) => Promise<ProjectConfigWriteResult>

// attempt makes one write. With confirm false it is the question: a change that loosens
// comes back as ask, and nothing has changed. Only the call made after the person said yes
// (confirm true) can loosen anything, and it is the daemon that decides what that is.
export async function attempt(write: Write, confirm: boolean): Promise<Outcome> {
  try {
    const r = await write(confirm)
    return { done: true, loosened: r.loosened ?? [], note: r.note, project: r.project }
  } catch (e) {
    const p = problemOf(e)
    if (p.code === 'confirmation_required') return { done: false, ask: p.loosened ?? [] }
    if (p.code === 'settings_changed') return { done: false, stale: true, message: p.message }
    return { done: false, problem: p }
  }
}

// What a loosening means, in a sentence. The daemon's own line (path: from → to) is shown
// beside it, and is the only thing that is ever sent: these words explain, they gate nothing.
export function allowedWords(l: Loosening): string {
  const p = l.path
  const mcp = /^mcp\.(.+)\.(enabled|enabled_tools|disabled_tools)$/.exec(p)
  switch (true) {
    case p === 'bridge':
      return 'Claude Code and Codex sessions in this project will be launched through the bridge.'
    case p === 'sandbox.network':
      return 'Commands in native sessions will be able to use the network.'
    case p === 'sandbox.writable':
      return `Sessions will be able to write to ${l.to}, outside the project’s folders.`
    case p === 'read_only':
      return `${l.from} will no longer be read-only, so sessions may change it.`
    case p === 'sandbox.env.inherit':
      return `Commands will see the environment variable ${l.to}.`
    case p === 'sandbox.env.exclude':
      return `Commands will see variables matching ${l.from}, which were held back.`
    case p === 'policy' && l.to !== '-':
      return `A new rule will apply: ${l.to}`
    case p === 'policy':
      return `The rule “${l.from}” will no longer apply, so what it held back is allowed.`
    case !!mcp && mcp[2] === 'enabled':
      return `The MCP server ${mcp[1]} will be turned back on.`
    case !!mcp && mcp[2] === 'disabled_tools':
      return `The tool ${l.from} on ${mcp[1]} will be allowed again.`
    case !!mcp && mcp[2] === 'enabled_tools':
      return l.to === 'any tool' ? `Any tool on ${mcp[1]} will be allowed, not only ${l.from}.` : `The tool ${l.to} on ${mcp[1]} will be allowed.`
    case p.startsWith('budget.') || p.startsWith('native.'):
      return l.to === 'none' ? `${p} will have no limit, where it was ${l.from}.` : `${p} will go up from ${l.from} to ${l.to}.`
  }
  return `${p}: ${l.from} → ${l.to}`
}

export const timeOf = (atMs: number) => new Date(atMs).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })

export const methodWords = (method: string) =>
  ({
    'project.config.set': 'Set a value',
    'project.config.unset': 'Reset a value',
    'project.config.replace': 'Replaced all settings',
    'project.update': 'Changed the project’s defaults',
  })[method] ?? method
