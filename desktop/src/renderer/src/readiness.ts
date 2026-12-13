import { useEffect, useState } from 'react'
import { type OmniClient, RpcError, type Session, type StatusResult } from '@ergonlabs/omni-client'

const WHILE_WAITING = 2000 // ms. Someone is editing a file and watching this screen
const WHILE_READY = 30_000

// useReadiness follows daemon.status. An older daemon has no such call, and then this
// stays undefined and the app does what it did before.
export function useReadiness(client: OmniClient | undefined): StatusResult | undefined {
  const [status, setStatus] = useState<StatusResult>()
  useEffect(() => {
    setStatus(undefined)
    if (!client) return
    let stopped = false
    let timer: ReturnType<typeof setTimeout> | undefined
    const ask = async () => {
      let next = WHILE_READY
      try {
        if (!document.hidden) {
          const got = await client.call('daemon.status', {})
          if (stopped) return
          setStatus(got)
          if (!got.ready) next = WHILE_WAITING
        } else {
          next = WHILE_WAITING
        }
      } catch (e) {
        if (e instanceof RpcError && e.code === 'method_not_found') return
        // A closed connection, which keepConnected is already handling.
      }
      if (!stopped) timer = setTimeout(() => void ask(), next)
    }
    void ask()
    return () => {
      stopped = true
      clearTimeout(timer)
    }
  }, [client])
  return status
}

export type SetupProblem = {
  scope: 'model' | 'sandbox'
  title: string
  body: string // the daemon's own words, which say what to do
  snippet?: string // what to add to omni.conf
}

const MODEL_SNIPPET = '[native]\nmodel = "your-model"'

const NO_MODEL: SetupProblem = {
  scope: 'model',
  title: 'Choose a model',
  body: 'omni has no default model. Pick one in Settings, under Models & accounts, or add one to omni.conf in your omni home, usually ~/.omni. Nothing needs restarting.',
  snippet: MODEL_SNIPPET,
}

// setupProblem is what stands between a person and a first turn, if anything does. The
// words are the daemon's, so this never judges for itself. The model comes first, because
// that's what a person can fix.
export function setupProblem(status: StatusResult): SetupProblem | undefined {
  if (!status.model.ready) {
    if (status.model.reasonCode === 'no_model') return NO_MODEL
    return { scope: 'model', title: 'omni can’t run a session yet', body: status.model.problem ?? 'The daemon didn’t say why.' }
  }
  if (status.sandbox.state !== 'available') {
    return { scope: 'sandbox', title: 'This machine can’t confine a session', body: status.sandbox.detail ?? 'The daemon didn’t say why.' }
  }
  return undefined
}

// sessionProblem is what would stop this session's next turn. A session that names
// its own model isn't held to what's wrong with the default.
export function sessionProblem(session: Pick<Session, 'kind' | 'model'>, status: StatusResult | undefined, answered: boolean): SetupProblem | undefined {
  if (session.kind !== 'native') return undefined
  // An older daemon can only say that nothing was named.
  if (!status) return !session.model && !answered ? NO_MODEL : undefined
  const problem = setupProblem(status)
  if (problem?.scope !== 'model') return problem
  return !session.model || session.model === status.model.default ? problem : undefined
}
