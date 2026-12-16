// Plain words for values the protocol sends. Every enum here is open, so each
// lookup falls back to the raw value.
import type { Session } from '../generated.js'

export type Glyph = { glyph: string; word: string; tone: 'needs' | 'run' | 'danger' | 'muted' | 'faint' }

const STATES: Record<string, Glyph> = {
  requires_action: { glyph: '●', word: 'Needs you', tone: 'needs' },
  running: { glyph: '◐', word: 'Running', tone: 'run' },
  waiting_for_capacity: { glyph: '◐', word: 'Waiting for capacity', tone: 'muted' },
  idle: { glyph: '○', word: 'Idle', tone: 'muted' },
  ended: { glyph: '✓', word: 'Ended', tone: 'faint' },
  unknown: { glyph: '?', word: 'Not running', tone: 'muted' },
}

export function stateOf(s: Pick<Session, 'state' | 'stuckWriter'>): Glyph {
  if (s.stuckWriter) return { glyph: '!', word: 'Not responding', tone: 'danger' }
  return STATES[s.state] ?? { glyph: '·', word: s.state, tone: 'muted' }
}

export function sessionLabel(s: Pick<Session, 'title' | 'createdAtMs'>, now = Date.now()): string {
  return s.title.text || `Session, ${relative(s.createdAtMs, now)}`
}

export const turnFailed = (s: Pick<Session, 'lastTurn'>): boolean => s.lastTurn?.outcome === 'failed'

export function relative(ms: number, now = Date.now()): string {
  const min = Math.floor((now - ms) / 60000)
  if (min < 1) return 'now'
  if (min < 60) return `${min}m ago`
  const hours = Math.floor(min / 60)
  if (hours < 24) return `${hours}h ago`
  return `${Math.floor(hours / 24)}d ago`
}

const OPTIONS: Record<string, string> = {
  allow_once: 'Allow once',
  allow_always: 'Always allow',
  reject_once: 'Reject',
  reject_always: 'Always reject',
}
export const optionLabel = (o: string): string => OPTIONS[o] ?? o

const DECIDED: Record<string, string> = {
  allow_once: 'Allowed once',
  allow_always: 'Always allowed',
  reject_once: 'Rejected',
  reject_always: 'Always rejected',
}
export const decisionLabel = (d: string): string => DECIDED[d] ?? d

// What an approval grants, from subject.escalation: a daemon fact.
const SCOPES: Record<string, string> = { network: 'Network access', full: 'Full access' }
export const scopeLabel = (e: string): string => SCOPES[e] ?? e

// Why the daemon ended a request itself, from an automatic decision's reasonCode.
const ENDED: Record<string, string> = {
  turn_interrupted: 'the turn was stopped',
  turn_failed: 'the turn failed',
  turn_completed: 'the turn ended',
  session_stopped: 'the session stopped',
  tree_limit: 'nobody answered in time',
  plan_expired: 'the step it was about expired',
  cut_off: 'a new message cut it off',
  stopped: 'you asked omni to stop',
}
export const endedLabel = (code: string | null | undefined): string => ENDED[code ?? ''] ?? 'the turn ended'

// deciderName reads ApprovalDecision.by, which is len:name:id for a client with an
// ID (G9). The format is the daemon's, so it falls back to the raw value.
export function deciderName(by: string, me = 'omni-desktop'): string {
  const m = /^(\d+):(.*)$/.exec(by)
  let name = by
  if (m) {
    const len = Number(m[1])
    const rest = m[2] as string
    if (rest[len] === ':') name = rest.slice(0, len)
  }
  // The app's own confirming client is the person too: it only answers through omni's dialog.
  return name === me || name === `${me}-approve` ? 'you' : name
}

const ENFORCEMENT: Record<string, string> = { sandbox: 'sandboxed', agent: 'folders not enforced' }
export const enforcementLabel = (e: string): string => ENFORCEMENT[e] ?? e

export function formatTokens(n: number): string {
  return n >= 1000 ? `${Math.round(n / 1000)}k` : String(n)
}
