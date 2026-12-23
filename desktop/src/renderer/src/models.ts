import type { ModelAgent, ModelInfo, ModelListResult, ModelProvider } from '@ergonlabs/omni-client'

// What a model picker shows, from model.list. The daemon decides what's offered and
// where each list came from; this only groups it and puts it into words.

export type ModelGroup = { name: string; label: string; models: ModelInfo[] }

const byName = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' })

// groups puts models under their provider, in the daemon's order, and sorts each
// provider's by name, as a provider lists them in none a person can follow. keep narrows them,
// as a new session can only take a model on what new sessions already run on.
export function groups(list: ModelListResult | undefined, keep?: (m: ModelInfo) => boolean): ModelGroup[] {
  if (!list) return []
  const providers = list.providers ?? []
  const models = (list.models ?? []).filter((m) => !keep || keep(m)).sort((a, b) => byName.compare(a.model, b.model))
  const out: ModelGroup[] = []
  for (const p of providers) {
    const mine = models.filter((m) => m.provider === p.name)
    if (mine.length > 0) out.push({ name: p.name, label: groupLabel(p), models: mine })
  }
  const rest = models.filter((m) => !providers.some((p) => p.name === m.provider))
  if (rest.length > 0) out.push({ name: '', label: 'Other', models: rest })
  return out
}

export function groupLabel(p: ModelProvider): string {
  switch (p.list) {
    case 'listed':
      return p.label
    case 'stale':
      return `${p.label} · may be out of date`
    default:
      return `${p.label} · from config`
  }
}

export const listedOn = (at: string | null | undefined) => (at ? new Date(at).toLocaleDateString(undefined, { day: 'numeric', month: 'short', year: 'numeric' }) : undefined)

// listLine says why a provider's list isn't its own fresh one, if it isn't. Providers
// held by the credential hold are said once, by heldLine, not each.
export function listLine(p: ModelProvider): string | undefined {
  if (p.reasonCode === 'held') return undefined
  const when = listedOn(p.listedAt)
  switch (p.list) {
    case 'listed':
      return undefined
    case 'stale':
      return `${p.label}: ${p.problem ?? 'this list may be out of date.'}${when ? ` Listed ${when}.` : ''}`
  }
  if (p.reasonCode === 'not_refreshed') return `${p.label} hasn’t shared its models yet. Choose Refresh model lists to see them. Until then you see the models you’ve set up.`
  if (p.problem) return `${p.label}: ${p.problem}`
  return undefined
}

export function heldLine(list: ModelListResult | undefined): string | undefined {
  const held = (list?.providers ?? []).filter((p) => p.reasonCode === 'held')
  if (held.length === 0) return undefined
  const names = held.map((p) => p.label).join(', ')
  return `omni isn’t asking ${names} for their models: so it shows the models you’ve set up instead.`
}

export function agentState(a: ModelAgent): string {
  switch (a.state) {
    case 'signed_in':
      return 'Ready'
    case 'signed_out':
      return 'Not signed in'
    case 'not_installed':
      return 'Not installed'
    default:
      return 'Didn’t say whether it’s signed in'
  }
}

// withSight is a model's name where only words can be drawn, saying if it can be
// shown pictures.
export const withSight = (model: string, sees: boolean | null | undefined) => (sees ? `${model} · sees pictures` : model)

// runsHere is a model a new session can name: one on what new sessions run on now,
// because session.create takes a model and not a backend.
export const runsHere = (list: ModelListResult | undefined) => (m: ModelInfo) => (m.backend ?? '') === (list?.backend ?? '')
