import type { Session } from '@ergonlabs/omni-client'

// Where a wrapped session's agent is, if it's anywhere. The daemon says unknown once no
// process is writing the session, and refuses input to one only a terminal can type into.
export type Where = 'terminal' | 'background' | 'stuck' | 'exited'

export const WHERE: Record<Where, string> = {
  terminal: 'Running in a terminal',
  background: 'Running in the background',
  stuck: 'Not responding',
  exited: 'Exited',
}

export function wrappedWhere(s: Pick<Session, 'kind' | 'state' | 'stuckWriter' | 'inputRefused'>): Where | undefined {
  if (!s.kind.startsWith('wrapped')) return undefined
  if (s.stuckWriter) return 'stuck'
  if (s.state === 'unknown' || s.state === 'ended') return 'exited'
  return s.inputRefused ? 'terminal' : 'background'
}
