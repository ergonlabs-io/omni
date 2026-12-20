import { RpcError } from '@ergonlabs/omni-client'
import type { ApproveAnswer, ApproveInput } from '../../main/approve'

// The window's way to the app's own approval: the daemon asks the person (main/approve.ts).
export type PersonYes = { decide(input: ApproveInput): Promise<ApproveAnswer> }

// A refusal that says how long the daemon won't ask is told to onPaused, for the card to
// count down. The daemon's own words are still shown unless it was the person's plain no:
// not every card shows the countdown (a clean session's step can go to the dialog too),
// and a press read as too fast, or a dialog that didn't run, has its own reason.
const answeredBy = (onPaused?: (untilMs: number) => void) => (a: ApproveAnswer) => {
  if (!a.ok && a.retryAfterMs && onPaused) onPaused(Date.now() + a.retryAfterMs)
  return a.ok || a.cancelled ? undefined : a.problem
}

// decideAs answers an approval, and says what went wrong, if anything worth saying. A
// yes the daemon takes only from the person, in a tainted session or on a step only a
// person may allow, goes to the app's own approval, which has the daemon ask the person. A no,
// and a yes in a clean session, go the usual way. A person-only step in a clean session
// is only known when the daemon refuses the usual way, which changes nothing.
//
// onPaused hears when the daemon will ask the person again (Date.now() + its wait, taken
// once its answer is here, so never earlier than its own end).
export async function decideAs(o: { tainted: boolean; app?: PersonYes; pipe: () => Promise<unknown>; input: ApproveInput; onPaused?: (untilMs: number) => void }): Promise<string | undefined> {
  const answered = answeredBy(o.onPaused)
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
