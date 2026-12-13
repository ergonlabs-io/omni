import type { BudgetCaps, KeyAddResult, KeyListResult, KeyScopeParams, ModelListResult, ModelProvider, Project, ProviderKey } from '@ergonlabs/omni-client'
import type { KeyAddAnswer, KeyAddInput } from '../../main/keyAdd'

// What the API providers section acts on. Every call but add goes over the app's
// connection. add goes to the main process, which alone sends a key to the daemon.
export type KeysApi = {
  list: () => Promise<KeyListResult>
  add: (input: KeyAddInput) => Promise<KeyAddAnswer>
  scope: (p: KeyScopeParams) => Promise<ProviderKey>
  remove: (provider: string) => Promise<KeyListResult>
  setDayCap: (dollars: number) => Promise<BudgetCaps>
  projects: () => Promise<Project[]>
}

const NAMES: Record<string, string> = { anthropic: 'Anthropic', openai: 'OpenAI' }

export const providerName = (name: string, models?: ModelListResult) =>
  models?.providers?.find((p) => p.name === name)?.label || NAMES[name] || name

// A row is one provider omni can use. A key row takes a key the person adds. Any other
// comes from omni.conf, so it's shown and changed there. Gateways have their own cards.
export type ProviderRow =
  | { kind: 'key'; name: string; label: string; key: ProviderKey }
  | { kind: 'config'; name: string; label: string; provider: ModelProvider }

export function providerRows(keys: KeyListResult | undefined, models?: ModelListResult): ProviderRow[] {
  const rows: ProviderRow[] = (keys?.keys ?? []).map((key) => ({ kind: 'key', name: key.provider, label: providerName(key.provider, models), key }))
  for (const p of models?.providers ?? []) {
    if (p.kind === 'gateway' || rows.some((r) => r.name === p.name)) continue
    rows.push({ kind: 'config', name: p.name, label: p.label || p.name, provider: p })
  }
  return rows
}

const nameOf = (p: { id: string; name?: string | null }, projects: Project[]) => p.name || projects.find((x) => x.id === p.id)?.name || p.id

const joined = (names: string[]) => (names.length <= 2 ? names.join(' and ') : `${names.slice(0, -1).join(', ')} and ${names.at(-1)}`)

// scopeWords is what a key covers, plainly.
export function scopeWords(k: ProviderKey, projects: Project[] = []): string {
  if (!k.added) return 'No key'
  if (k.allProjects) return 'Every project'
  const names = (k.projects ?? []).map((p) => nameOf(p, projects))
  return names.length ? joined(names) : 'No project yet'
}

export const covers = (k: ProviderKey, project: string | undefined) => !!project && k.added && (k.allProjects || (k.projects ?? []).some((p) => p.id === project))

const ids = (k: ProviderKey) => (k.projects ?? []).map((p) => p.id)

// Each change says the whole scope, as key.scope replaces what a key covered.
export const enableIn = (k: ProviderKey, project: string): KeyScopeParams => ({ provider: k.provider, projects: [...new Set([...ids(k), project])] })
export const disableIn = (k: ProviderKey, project: string): KeyScopeParams => ({ provider: k.provider, projects: ids(k).filter((id) => id !== project) })
export const everyProject = (k: ProviderKey): KeyScopeParams => ({ provider: k.provider, allProjects: true })
// onlyIn narrows a key that covered every project. With no project at hand it covers none.
export const onlyIn = (k: ProviderKey, project: string | undefined): KeyScopeParams => ({ provider: k.provider, projects: project ? [project] : [] })

// The field a key is typed in. It's never in React state: the page reads it once, at
// the moment it's sent, and empties it then.
export type KeyField = { value: string }

export function takeKey(field: KeyField | null | undefined): string {
  if (!field) return ''
  const key = field.value
  field.value = ''
  return key
}

export type AddForm = { provider: string; scope: 'project' | 'all'; project?: string }

// Added is everything the page keeps from an add, and it never holds the key.
export type Added = { result?: KeyAddResult; problem?: string }

// submitKey takes the key out of the field, sends it, and returns what to keep. The key
// lives only in this call, and anything that comes back quoting it has it taken out.
export async function submitKey(add: KeysApi['add'] | undefined, form: AddForm, field: KeyField | null | undefined): Promise<Added> {
  const key = takeKey(field)
  if (!add) return { problem: 'This app can only add a key in its own window.' }
  if (!key.trim()) return { problem: 'Type or paste the key.' }
  if (form.scope === 'project' && !form.project) return { problem: 'Choose a project, or every project.' }
  const input: KeyAddInput = form.scope === 'all' ? { provider: form.provider, key, allProjects: true } : { provider: form.provider, key, projects: [form.project as string] }
  let answer: KeyAddAnswer
  try {
    answer = await add(input)
  } catch {
    return { problem: 'omni didn’t add the key.' }
  }
  const kept: Added = answer.ok ? { result: answer.result } : { problem: answer.problem }
  const trimmed = key.trim()
  return JSON.stringify(kept).includes(trimmed) ? { problem: 'omni didn’t add the key.' } : kept
}

// A day's cap typed as dollars. Zero takes the cap away.
export function dollars(typed: string): number | string {
  const n = Number(typed.trim().replace(/^\$/, ''))
  if (!typed.trim() || !Number.isFinite(n) || n < 0) return 'A spend cap is a number of dollars, or 0 for none.'
  return Math.round(n * 100) / 100
}

// KeyFix is what would mend a session refused for a missing key: a key to add, or one
// to enable in its project. The daemon's notice names the command that would do it.
export type KeyFix = { provider: string; action: 'add' | 'enable' }

const FIX = /\bomni key (add|enable) ([a-z][a-z0-9_-]*)/

export function keyFix(notice: { code: string; text: string }): KeyFix | undefined {
  if (notice.code !== 'session_cannot_run' && notice.code !== 'no_credential') return undefined
  const m = FIX.exec(notice.text)
  return m ? { provider: m[2] as string, action: m[1] as 'add' | 'enable' } : undefined
}

// The fix as it stands now, from key.list, since the notice is about the moment it was
// written: a key may have been added or enabled since.
export function fixNow(fix: KeyFix, keys: KeyListResult | undefined, project: string | undefined): 'add' | 'enable' | 'done' | undefined {
  const k = keys?.keys?.find((x) => x.provider === fix.provider)
  if (!keys) return undefined
  if (!k?.added) return 'add'
  return covers(k, project) ? 'done' : 'enable'
}
