import { useEffect, useMemo, useState } from 'react'
import {
  type ApprovalDecision,
  type Consequence,
  type ApprovalRefusal,
  type ApprovalRequest,
  deciderName,
  decisionLabel,
  endedLabel,
  formatCommand,
  optionLabel,
  scopeLabel,
} from '@ergonlabs/omni-client'
import { askedFor, networkReach } from './approvalWords'
import { AskCard } from './AskCard'
import { sourceName } from './askForm'
import { appApproves, AtATerminal, openOptions } from './AtATerminal'
import { allowGate, ends, expectsAddress, followWholeAddress, type ReadCapture, valueLabel, type WholeAddresses, type WholeState } from './consequence'
import { Icon } from './Icon'
import { CommandLines, Marked, MarkedLines } from './Marked'
import type { Decide } from './useScenarioLog'

type Props = {
  request: ApprovalRequest
  decision?: ApprovalDecision
  tainted: boolean
  refusal?: ApprovalRefusal | null
  onDecide: Decide
  onTellWhy: () => void
  readCapture?: ReadCapture // undefined while the connection is down, or with no daemon
  whole?: WholeAddresses // what reading the whole address came to, given rather than read: for tests and the gallery
  here?: boolean // whether this window can give a person's yes (appApproves), given: for tests and the gallery
}

// The strictest component in the app, because a mistake here runs a command. See
// §5 of docs/design.md. Buttons come only from the request's options, nothing here
// takes focus, and everything the agent wrote is drawn as a quotation.
export function ApprovalCard({ request, decision, tainted, refusal, onDecide, onTellWhy, readCapture, whole: given, here = appApproves() }: Props) {
  const whole = useWholeAddress(request.subject.consequence, !decision && request.subject.type !== 'ask', readCapture, given)
  if (decision?.isAutomatic) {
    return (
      <div className="line">
        <Icon name="x" size={14} />
        <span>
          Ended without an answer because {endedLabel(decision.reasonCode)}: <Marked text={askedFor(request.title)} />
        </span>
      </div>
    )
  }
  const { subject } = request
  if (decision) {
    const allowed = decision.decision.startsWith('allow')
    return (
      <div className="line">
        <Icon name={allowed ? 'check' : 'x'} size={14} />
        <span>
          {subject.type === 'ask' ? (
            <>
              {allowed ? 'Answered' : 'Declined'} by {deciderName(decision.by)}: a question from <Marked text={sourceName(subject.source)} />
            </>
          ) : (
            <>
              {decisionLabel(decision.decision)} by {deciderName(decision.by)}: <Marked text={askedFor(request.title)} />
            </>
          )}
        </span>
      </div>
    )
  }
  if (subject.type === 'ask') return <AskCard request={request} tainted={tainted} refusal={refusal} onDecide={onDecide} here={here} />
  const options = openOptions(request, refusal, here)
  const known = subject.type === 'tool' || subject.type === 'message'
  const reach = subject.escalation === 'network' ? networkReach(request.title) : undefined
  const gate = allowGate(whole)

  return (
    <section className="card" aria-label="Approval request">
      <div className="card-h">
        <span className="card-dot" />
        <span>Needs your approval</span>
        {tainted && (
          <span className="card-taint">
            <Icon name="shieldOff" size={14} /> Tainted session
          </span>
        )}
      </div>
      <div className="card-b">
        <div>
          {subject.escalation && (
            <div className="grants">
              Grants: <Marked text={scopeLabel(subject.escalation)} />
            </div>
          )}
          <div className={subject.escalation ? 'card-title' : 'grants'}>
            <Marked text={reach?.title ?? request.title} />
          </div>
        </div>
        {reach && (
          <div className="reach">
            <div className="label">Can reach</div>
            <ul>
              {reach.can.map((c) => (
                <li key={c}>{c}</li>
              ))}
            </ul>
            <p>{reach.rest}</p>
          </div>
        )}
        {subject.consequence && <ConsequenceFacts consequence={subject.consequence} whole={whole} />}
        {subject.command ? (
          <Command command={subject.command} name={request.reasonCode === 'mcp_sampling' ? 'Whole prompt' : subject.tool === 'mcp' ? 'Exact request' : 'Exact command'} />
        ) : (
          !known && (
            <div>
              <div className="label">
                Unrecognised request: <Marked text={String(subject.type)} />
              </div>
              <div className="cmd">
                <MarkedLines text={JSON.stringify(subject, null, 2)} />
              </div>
            </div>
          )
        )}
        {request.justification && (
          <blockquote className="why">
            <div className="label">The agent says</div>
            <div className="why-text">
              <MarkedLines text={request.justification} />
            </div>
          </blockquote>
        )}
        {refusal && <AtATerminal refusal={refusal} here={here} />}
        {gate === 'wait' && <div className="label">Allowing waits until the whole address has been read.</div>}
        <div className="acts">
          {options.map((o) => {
            const allows = o.startsWith('allow')
            return (
              <button key={o} className="btn" disabled={allows && gate === 'wait'} onClick={() => onDecide(request.approvalId, o)}>
                {optionLabel(o)}
                {allows && gate === 'blind' && ' without seeing the whole address'}
              </button>
            )
          })}
          {options.includes('reject_once') && (
            <button
              className="btn ghost"
              onClick={() => {
                onDecide(request.approvalId, 'reject_once')
                onTellWhy()
              }}
            >
              Reject and tell it why
            </button>
          )}
        </div>
      </div>
    </section>
  )
}

// useWholeAddress reads the whole address a step goes to, while its card is open.
function useWholeAddress(c: Consequence | null | undefined, open: boolean, read: ReadCapture | undefined, given: WholeAddresses | undefined): WholeState {
  const expects = expectsAddress(c)
  const sha256 = c?.detail?.sha256
  const session = c?.detail?.session ?? undefined
  const [found, setFound] = useState<WholeAddresses>({ state: 'reading' })
  useEffect(() => {
    if (given || !open || !expects || !sha256 || !read) return
    return followWholeAddress(read, { sha256, session }, setFound)
  }, [given, open, expects, sha256, session, read])
  if (!expects) return { state: 'none' }
  if (given) return given
  if (!sha256 || !read) return { state: 'unavailable' }
  return found
}

// ConsequenceFacts is what a browser step does, in omni's words, with its exact values
// drawn as values: a model wrote them, and a page may have.
function ConsequenceFacts({ consequence: c, whole }: { consequence: Consequence; whole: WholeState }) {
  const facts: [string, string][] = [['Site', c.site]]
  if (c.sendsTo) facts.push(['Sends to', c.sendsTo])
  facts.push(['Browser', c.browser])
  if (c.data) facts.push(['Data', c.data])
  facts.push(['Undo', c.undoText])
  return (
    <div className="consequence">
      {facts.map(([label, text]) => (
        <div key={label}>
          <span className="label">{label}: </span>
          <Marked text={text} />
        </div>
      ))}
      {(c.values ?? []).map((v, i) => (
        <div key={`v${i}`}>
          <div className="label">{valueLabel(v.label)}</div>
          <div className="cmd">
            <Marked text={v.value} />
          </div>
        </div>
      ))}
      <WholeAddressView found={whole} />
    </div>
  )
}

const count = (n: number) => n.toLocaleString('en')

// WholeAddressView draws the whole addresses a step goes to, query and all, as plain
// text: React escapes it, and Marked shows a control or hidden character as a mark. A
// long one shows its two ends, with the rest a click away; where none can be shown,
// it says so, so the address above is never taken for all of it.
export function WholeAddressView({ found }: { found: WholeState }) {
  switch (found.state) {
    case 'none':
      return null
    case 'reading':
      return <div className="label">Reading the whole address…</div>
    case 'unavailable':
      return <div className="label">The whole address isn’t available to this client, so what its query sends isn’t shown.</div>
    case 'gone':
      return <div className="label">The whole address is no longer kept, so what its query sends isn’t shown.</div>
    case 'failed':
      return (
        <div className="label">
          The whole address couldn’t be read (<Marked text={found.why} />), so what its query sends isn’t shown.
        </div>
      )
    case 'shown':
      return found.addresses.map((a, i) => {
        const cut = ends(a)
        return (
          <div key={i}>
            <div className="label">Whole address, with what it sends{cut && ': its start'}</div>
            <div className="cmd">
              <Marked text={cut ? cut.start : a.whole} />
            </div>
            {cut && (
              <>
                <div className="label">
                  {count(cut.between)} characters between its start and its end are not shown, which may carry data.
                </div>
                <details>
                  <summary>Show all {count(a.total)} characters</summary>
                  <div className="cmd">
                    <Marked text={a.whole} />
                  </div>
                </details>
                <div className="label">Its end</div>
                <div className="cmd">
                  <Marked text={cut.end} />
                </div>
              </>
            )}
          </div>
        )
      })
  }
}

function Command({ command, name }: { command: string; name: string }) {
  const { lines, lineCount } = useMemo(() => formatCommand(command), [command])
  return (
    <div>
      <div className="label">
        {name} · {lineCount} {lineCount === 1 ? 'line' : 'lines'}
      </div>
      <div className="cmd">
        <CommandLines lines={lines} />
      </div>
    </div>
  )
}

