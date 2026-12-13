// What omni's own stop (the daemon's session.stop, the same call `omni stop` makes) did,
// in the words a person sees. The model is not asked and has no say, so the app words it.
export type StopOutcome = { interrupted: string[]; browser: 'stopped' | 'not_running' | 'unknown' }

// How long Stop can be pending before the app offers Force stop beside it.
export const STUCK_AFTER_MS = 8_000

export function toOutcome(r: { interrupted?: string[] | null; browser?: string }): StopOutcome {
  const browser = r.browser === 'stopped' || r.browser === 'not_running' ? r.browser : 'unknown'
  return { interrupted: r.interrupted ?? [], browser }
}

// describeStop says what a stop reached. Nothing here claims more than the daemon said.
export function describeStop(o: StopOutcome): string[] {
  const out: string[] = []
  const n = o.interrupted.length
  if (n === 0) out.push('The turn had already ended, so there was nothing to stop.')
  else if (n === 1) out.push('The turn was cut off.')
  else out.push(`The turn was cut off, and so were the turns of ${n - 1} ${n === 2 ? 'session' : 'sessions'} it started.`)
  if (n > 0) out.push('A step that was running stopped, and a question waiting for an answer was answered no.')
  if (o.browser === 'stopped') out.push('The browser stopped loading.')
  else if (o.browser === 'not_running') out.push('The browser wasn’t running.')
  out.push('The session stays. Send a message when you want it to go on.')
  return out
}

export const FORCE_STOP_WARNING =
  'Force stop ends this session’s turn now, without asking the model. A step in the middle of running is cut off, a question waiting for an answer is answered no, and the turns of sessions it started stop too. Its browser stops loading. The session stays, and you can talk to it again.'
