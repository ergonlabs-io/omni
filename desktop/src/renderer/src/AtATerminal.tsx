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
// app can give a person's yes, every option is open, with no first: a yes there takes
// the person's own confirmation as well as a click.
export const openOptions = (request: ApprovalRequest, refusal?: ApprovalRefusal | null, here = false) => {
  const options = request.options ?? []
  if (!refusal) return options
  if (here) return [...options.filter((o) => !o.startsWith('allow')), ...options.filter((o) => o.startsWith('allow'))]
  return options.filter((o) => refusal.answers?.includes(o))
}

// A yes that has to come from the person. Where the app can ask them, it says it will.
// Where it can't, it shows the daemon's words and what to run in Terminal: the app
// can't run it for you, and that's the point of it.
export function AtATerminal({ refusal, here = false }: { refusal: ApprovalRefusal; here?: boolean }) {
  const command = useCommand(refusal.command)
  if (here) {
    return (
      <div className="terminal-only">
        <div>This session read something from outside, so a yes has to be yours: omni shows you exactly what it would allow in a system dialog, and allows it only if you choose Allow there.</div>
        <details>
          <summary>Or answer in Terminal</summary>
          <div className="cmd terminal-cmd">
            <span>{command}</span>
            <Copy text={command} label="Copy command" />
          </div>
        </details>
      </div>
    )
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
