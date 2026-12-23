import { useMemo, useState } from 'react'
import type { Scenario } from '../../fixtures'
import { fixtureKeys, fixtureSetup } from '../../fixtures/settings'
import type { KeyFixApi } from './KeyFix'
import type { Actions } from './SessionView'
import { applyDelta, applyEntry, initial, type LogState, replay } from '@ergonlabs/omni-client'
import { FIXTURE_PASSWORD, noticeAsks, type DocumentAsk, type PasswordApi } from './passwords'
import type { AttachApi } from './useAttachments'

// message is what the person tells the agent with a no.
// stop, with a no, asks the agent to stop trying: see ApprovalCard's TellWhy.
export type Decide = (approvalId: string, decision: string, response?: unknown, message?: string, stop?: boolean) => void

// The gallery has no daemon. It shows the limits a real one reports, and holds a file
// where it would be going up.
const attach: AttachApi = {
  limits: () =>
    Promise.resolve({
      maxFileBytes: 32 << 20,
      maxChunkBytes: 4 << 20,
      maxPerMessage: 10,
      maxPerSession: 100,
      maxSessionBytes: 512 << 20,
      maxStagedPerClient: 32,
      maxStagedBytes: 512 << 20,
    }),
  upload: () => new Promise(() => {}),
  discard: () => Promise.resolve(),
}

const mcp = fixtureSetup().mcp

// The gallery's key fix: the key is enabled in no project, and Add opens nothing.
const keys = fixtureKeys('one')
const keyFix: KeyFixApi = {
  list: keys.list,
  enable: async (provider) => void (await keys.scope({ provider, projects: ['prj_1', 'prj_2'] })),
  add: () => {},
  project: 'prj_2',
  projectName: 'website',
}

// useScenarioLog plays a fixture through the reducer, the way a subscription will.
// A decision appends what the daemon would write, so cards behave as they will.
// The gallery's password: one file waits, and one word opens it.
export function fixturePasswords(asks: DocumentAsk[]): PasswordApi {
  let waiting = [...asks]
  return {
    asks: async () => [...waiting],
    send: async (hash, password) => {
      if (!waiting.some((a) => a.hash === hash)) return { ok: false, problem: 'no document in this session is waiting for that password', code: 'invalid_params' }
      if (password !== FIXTURE_PASSWORD) return { ok: false, problem: 'That password didn’t open the file. Try it again.', code: 'wrong_password', wrong: true }
      waiting = waiting.filter((a) => a.hash !== hash)
      return { ok: true }
    },
  }
}

export function useScenarioLog(scenario: Scenario): { scenario: Scenario; log: LogState; actions: Actions } {
  const start = useMemo(() => {
    const entries = replay(initial(scenario.session, scenario.windowStart), scenario.entries)
    return (scenario.deltas ?? []).reduce(applyDelta, entries)
  }, [scenario])
  const [log, setLog] = useState(start)

  const decide: Decide = (approvalId, decision, _response, message, stop) =>
    setLog((s) =>
      applyEntry(s, {
        seq: s.cursor + 1,
        sessionId: scenario.session.id,
        epoch: 1,
        emittedAtMs: Date.now(),
        item: {
          id: `decision:${approvalId}`,
          kind: 'approval_decision',
          approvalId,
          decision,
          by: 'omni-desktop',
          isAutomatic: false,
          ...(message ? { message } : {}),
          ...(stop ? { stop } : {}),
        },
      }),
    )
  // The daemon moves a session on once it's answered, so the fixture has to as well.
  const waiting = scenario.pending?.some((r) => !log.decisions.has(r.approvalId))
  const answered = scenario.session.state === 'requires_action' && !waiting
  const session = answered ? { ...scenario.session, state: 'running' } : scenario.session
  const idle = () => Promise.resolve()
  const passwords = useMemo(() => fixturePasswords(noticeAsks(scenario.entries.map((e) => e.item))), [scenario])
  return { scenario: { ...scenario, session }, log, actions: { decide, send: idle, stop: idle, resume: idle, retry: idle, forceStop: idle, forceStopTurn: () => Promise.resolve({ interrupted: [scenario.session.id], browser: 'not_running' as const }), attach, mcp, keyFix, passwords } }
}
