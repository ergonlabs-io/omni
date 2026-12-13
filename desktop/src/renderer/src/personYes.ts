import { RpcError } from '@ergonlabs/omni-client'
import type { ApproveAnswer, ApproveInput } from '../../main/approve'

// The window's way to the app's own approval: the daemon asks the person (main/approve.ts).
export type PersonYes = { decide(input: ApproveInput): Promise<ApproveAnswer> }

const answered = (a: ApproveAnswer) => (a.ok || a.cancelled ? undefined : a.problem)

// decideAs answers an approval, and says what went wrong, if anything worth saying. A
// yes the daemon takes only from the person, in a tainted session or on a step only a
// person may allow, goes to the app's own approval, which has the daemon ask the person. A no,
// and a yes in a clean session, go the usual way. A person-only step in a clean session
// is only known when the daemon refuses the usual way, which changes nothing.
export async function decideAs(o: { tainted: boolean; app?: PersonYes; pipe: () => Promise<unknown>; input: ApproveInput }): Promise<string | undefined> {
  const allows = o.input.decision.startsWith('allow')
  if (allows && o.tainted && o.app) return answered(await o.app.decide(o.input))
  try {
    await o.pipe()
    return undefined
  } catch (e) {
    // Someone else answered first, and the log will say so.
    if (e instanceof RpcError && e.code === 'already_decided') return undefined
    if (allows && o.app && e instanceof RpcError && e.code === 'not_permitted') return answered(await o.app.decide(o.input))
    return e instanceof Error ? e.message : String(e)
  }
}
