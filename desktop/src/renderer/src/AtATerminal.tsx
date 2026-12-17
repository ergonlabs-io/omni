import type { ApprovalRefusal, ApprovalRequest } from '@ergonlabs/omni-client'
import { useCommand } from './cliCommand'
import { Copy } from './Copy'

// appApproves says whether this window can ask for a yes only a person may: the app's
// main process asks the daemon, which asks the person in a system dialog of its own. A
// page can't give one by itself. Run from source, or with no app around
// it (the web preview, tests), it can't.
export const appApproves = () => typeof window !== 'undefined' && !!window.omni?.approvals

// What can be answered from here. The daemon's word, not a guess from `tainted`, and it
// names what's left, so an option this build has never heard of stays off. Where the
// app can give a person's yes, every option is open: a yes there takes the person's
// own confirmation as well as a click. Allows come first and noes after, on every
// card, so Allow once is always in the same place and a hand used to one card finds
// the same button on the next.
export const openOptions = (request: ApprovalRequest, refusal?: ApprovalRefusal | null, here = false) => {
  const options = request.options ?? []
  const open = !refusal || here ? options : options.filter((o) => refusal.answers?.includes(o))
  return [...open.filter((o) => o.startsWith('allow')), ...open.filter((o) => !o.startsWith('allow'))]
}

// A yes that has to come from the person. Where the app can ask them, it says it will.
// Where it can't, it shows the daemon's words and what to run in Terminal: the app
// can't run it for you, and that's the point of it.
// A step in omni's browser is the exception: in omni's own signed app, the press is the
// yes (the daemon checks the app's signature), and only elsewhere does the dialog follow.
export function AtATerminal({ refusal, here = false, browser = false }: { refusal: ApprovalRefusal; here?: boolean; browser?: boolean }) {
  const command = useCommand(refusal.command)
  if (here && browser) {
    return <div className="terminal-only">Choosing Allow here is your yes. If omni can’t confirm this is its own signed app, it asks you once more in a dialog of its own.</div>
  }
  if (here) {
    return <div className="terminal-only">When you choose Allow, omni asks you once more in a dialog of its own, so it knows the yes is yours.</div>
  }
  return (
    <div className="terminal-only">
      <div>{refusal.reason}</div>
      <div className="cmd terminal-cmd">
        <span>{command}</span>
        <Copy text={command} label="Copy command" />
      </div>
    </div>
  )
}
