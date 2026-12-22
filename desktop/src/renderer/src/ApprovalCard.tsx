import { useEffect, useMemo, useState } from 'react'
import {
  type Action,
  type ApprovalDecision,
  type Consequence,
  type ApprovalRefusal,
  type ApprovalRequest,
  type ScheduleTerms,
  deciderName,
  decisionLabel,
  endedLabel,
  formatCommand,
  optionLabel,
  scopeLabel,
} from '@ergonlabs/omni-client'
import { pauseWords, usePausedFor } from './asksPaused'
import { askedFor, callArgs, editParts, fullReach, type Part, networkReach, sites, unaskedWords, WHY_ASKED_LEAD, WHY_ASKED_TAIL } from './approvalWords'
import { AskCard } from './AskCard'
import { sourceName } from './askForm'
import { appApproves, AtATerminal, openOptions } from './AtATerminal'
import { allowPointing, useUnpointOnGo } from './pointing'
import { allowGate, ends, expectsAddress, expectsTyped, followWholeAddress, type ReadCapture, valueLabel, type WholeAddresses, type WholeState, withheldTyped } from './consequence'
import { Icon } from './Icon'
import { CommandLines, Marked, MarkedLines } from './Marked'
import type { Decide } from './useScenarioLog'

// The browser's tiers, the steps the daemon takes one press for from the signed app.
const BROWSER_TIERS = new Set(['0', '1', '2', 'practice'])

type Props = {
  request: ApprovalRequest
  decision?: ApprovalDecision
  tainted: boolean
  taintWhy?: string | undefined // the reason of the session's first taint mark, if the log window has it
  refusal?: ApprovalRefusal | null
  onDecide: Decide
  onTellWhy?: () => void // kept for callers; the card asks why itself
  readCapture?: ReadCapture // undefined while the connection is down, or with no daemon
  whole?: WholeAddresses // what reading the whole address came to, given rather than read: for tests and the gallery
  here?: boolean // whether this window can give a person's yes (appApproves), given: for tests and the gallery
  stops?: boolean // whether a no can ask the agent to stop: a native session that is nobody's child
}

// The strictest component in the app, because a mistake here runs a command. See
// §5 of docs/design.md. Buttons come only from the request's options, nothing here
// takes focus, and everything the agent wrote is drawn as a quotation. omni's question
// and its one line for the step lead; what exactly would run follows, whole.
export function ApprovalCard({ request, decision, tainted, taintWhy, refusal, onDecide, readCapture, whole: given, here = appApproves(), stops = false }: Props) {
  const whole = useWholeAddress(request.subject.consequence, request.subject.action, !decision && request.subject.type !== 'ask', readCapture, given)
  const [telling, setTelling] = useState(false)
  const pausedFor = usePausedFor()
  useUnpointOnGo(request.approvalId, !!decision)
  if (decision?.isAutomatic) {
    return (
      <div className="line">
        <Icon name="x" size={14} />
        <span>
          Ended without an answer because {endedLabel(decision.reasonCode)}: <Marked text={whatItWas(request)} />
        </span>
      </div>
    )
  }
  const { subject } = request
  if (decision) return <Decided request={request} decision={decision} />
  if (subject.type === 'ask') return <AskCard request={request} tainted={tainted} refusal={refusal} onDecide={onDecide} here={here} />
  const options = openOptions(request, refusal, here)
  const known = subject.type === 'tool' || subject.type === 'message'
  const reach = subject.escalation === 'network' ? networkReach(request.title) : undefined
  const full = subject.escalation === 'full' ? fullReach(request.title) : undefined
  const gate = allowGate(whole)
  const trashed = subject.tool === 'trash' && !subject.source && !subject.wrapped && request.described ? trashPaths(subject.command) : []
  const hosts = subject.hosts ?? []
  // A long command folds away only where nothing from outside could be in it and it
  // leaves the sandbox for nothing: elsewhere every line is shown, as the dialog does.
  const folds = !tainted && !subject.escalation && !request.described
  // A step omni could say, drawn as its exact pieces under their names; the call as sent
  // stays one press away. An edit in a form not drawn here keeps its JSON open.
  const parts = subject.tool === 'edit' && !subject.source && !subject.wrapped && request.described && subject.command ? editParts(subject.command) : undefined
  const plan = subject.schedule ?? undefined
  // A Trash call omni could say is drawn as the exact paths, one a line, with the call as
  // sent one press away.
  const moves = trashed.length > 0 ? [{ label: 'Exactly what it moves', text: trashed.join('\n') }] : undefined
  // While the daemon won't ask after a no, an Allow that goes to its dialog is off and
  // says why. A browser step's press can be the yes itself from the signed app, which
  // the pause doesn't hold back, so it stays on there, with the same words.
  const paused = pausedFor > 0 && (tainted || request.reasonCode === 'person_only')
  const held = paused && !BROWSER_TIERS.has(subject.action?.tier ?? '')

  return (
    <section className="card" aria-label="Approval request">
      <div className="card-h">
        <span className="card-dot" />
        <span>Needs your approval</span>
      </div>
      <div className="card-b">
        <div className="asks">
          <div className="ask-q">
            <Marked text={request.question || reach?.title || request.title} />
          </div>
          {request.summary && (
            <div className={request.described ? 'ask-line' : 'ask-line unknown'}>
              <Marked text={request.summary} />
            </div>
          )}
          {subject.server && request.question && (
            // What omni found about an MCP server: where it is configured, where it
            // starts or which host it is, and a look-alike warning. The plain question
            // above says none of it, so omni's own sentence is shown, quoted parts and all.
            <div className="reach server-facts">
              <Marked text={request.title} />
            </div>
          )}
          {!request.question && subject.escalation && (
            <div className="grants">
              Grants: <Marked text={scopeLabel(subject.escalation)} />
            </div>
          )}
        </div>
        {tainted && (
          <div className="why-asked">
            <span className="why-asked-q">Why am I asked?</span> {WHY_ASKED_LEAD}
            {taintWhy ? (
              <>
                : <Marked text={taintWhy} />, {WHY_ASKED_TAIL}
              </>
            ) : (
              <>, {WHY_ASKED_TAIL}</>
            )}
          </div>
        )}
        {(subject.unasked ?? 0) > 0 && (
          // The daemon's count, in its words: it names no file, as the names were
          // chosen by what the session read.
          <div className="reach">
            <div className="label">This command can run or read {unaskedWords(subject.unasked ?? 0)}</div>
            <p>What they do isn't shown here.</p>
          </div>
        )}
        {hosts.length > 0 && (
          <div className="reach">
            <div className="label">From now on, commands you allow can reach</div>
            <ul>
              {sites(hosts).map((h) => (
                <li key={h}>
                  <Marked text={h} />
                </li>
              ))}
            </ul>
          </div>
        )}
        {reach && (
          <div className="reach">
            <div className="label">With internet access, commands can reach</div>
            <ul>
              {reach.can.map((c) => (
                <li key={c}>{c}</li>
              ))}
            </ul>
            <p>{reach.rest}</p>
          </div>
        )}
        {full && (
          // Full access in everyday words, and how serious it is. omni's own words for it
          // stay one press away, unchanged.
          <div className="reach full-reach">
            <div className="label">With full access, this command could</div>
            <ul>
              {full.can.map((c) => (
                <li key={c}>{c}</li>
              ))}
            </ul>
            <p>{full.rest}</p>
            <p className="serious">Only allow this if you know why this command needs it.</p>
            <details className="cmd-fold">
              <summary>omni's full description</summary>
              <Marked text={request.title} />
            </details>
          </div>
        )}
        {subject.escalation && !reach && !full && request.question && hosts.length === 0 && (
          // omni's own words for what leaving the sandbox opens, where the card has no
          // shorter list for them.
          <div className="reach">
            <div className="label">
              <Marked text={scopeLabel(subject.escalation)} />
            </div>
            <Marked text={request.title} />
          </div>
        )}
        {subject.consequence && <ConsequenceFacts consequence={subject.consequence} whole={whole} />}
        {plan && <ScheduleFacts terms={plan} />}
        {parts && <PartsView parts={parts} />}
        {moves && <PartsView parts={moves} />}
        {subject.command && (plan || parts || moves) ? (
          <details className="cmd-fold">
            <summary>Details: the exact call</summary>
            <Command command={subject.command} name="Exactly what it sends" folds={false} />
          </details>
        ) : subject.command ? (
          <Command command={subject.command} name={request.reasonCode === 'mcp_sampling' ? 'Whole prompt' : subject.tool === 'trash' && !subject.source && !subject.wrapped ? 'Exactly what it moves' : subject.tool === 'browser_request_takeover' && !subject.source ? 'Its reason, in its own words' : subject.tool === 'mcp' ? 'Exactly what it sends' : 'Exactly what it runs'} folds={folds} />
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
        {refusal && <AtATerminal refusal={refusal} here={here} browser={BROWSER_TIERS.has(subject.action?.tier ?? '')} />}
        {gate === 'closed' && <div className="label">What omni kept for this step doesn’t match what it asks, so it can’t be allowed. Reject it, and the agent can try again.</div>}
        {paused && (
          <div className="label paused" role="status">
            {pauseWords(pausedFor)}
          </div>
        )}
        {gate === 'wait' && <div className="label">Allowing waits until {expectsAddress(subject.consequence) ? 'the whole address' : 'what it types'} has been read.</div>}
        <div className="acts">
          {options.map((o) => {
            const allows = o.startsWith('allow')
            if (allows && gate === 'closed') return null
            return (
              <button
                key={o}
                className="btn"
                disabled={allows && (gate === 'wait' || held)}
                onClick={() => onDecide(request.approvalId, o)}
                {...(allows ? allowPointing(request.approvalId, o) : {})}
              >
                {o === 'allow_once' && grantsSite(subject.consequence) ? 'Allow for this task' : optionLabel(o)}
                {allows && gate === 'blind' && (expectsAddress(subject.consequence) ? ' without seeing the whole address' : ' without seeing what it types')}
              </button>
            )
          })}
          {options.includes('reject_once') && !telling && (
            <button className="btn ghost" onClick={() => setTelling(true)}>
              Reject and tell it why
            </button>
          )}
        </div>
        {telling && (
          <TellWhy
            onSend={(why) => onDecide(request.approvalId, 'reject_once', undefined, why)}
            onStop={stops ? (why) => onDecide(request.approvalId, 'reject_once', undefined, why || undefined, true) : undefined}
            onCancel={() => setTelling(false)}
          />
        )}
      </div>
    </section>
  )
}

// MAX_WHY is the most the daemon takes with a no, in bytes; the box counts characters,
// so it stops well short for any language.
const MAX_WHY = 500

// TellWhy is where the person says why they said no, or what to do instead. It goes to
// the agent with the no, as their words. Return in the box is a new line, never a send.
// Where omni's loop can hold the agent to it (onStop), the person also picks whether it
// stops there and tells them, or goes on with their words: a model told "stop" in words
// alone has gone on looking for another way. Stopping needs no words.
export function TellWhy({ onSend, onStop, onCancel }: { onSend: (why: string) => void; onStop?: (why: string) => void; onCancel: () => void }) {
  const [why, setWhy] = useState('')
  const said = why.trim()
  return (
    <div className="tell-why">
      <label>
        <span className="label">{onStop ? 'Tell the agent why, or what to do instead (you can leave this empty to stop)' : 'Tell the agent why, or what to do instead'}</span>
        <textarea value={why} maxLength={MAX_WHY} rows={3} onChange={(e) => setWhy(e.target.value)} />
      </label>
      <div className="acts">
        {onStop && (
          <button className="btn" onClick={() => onStop(said)}>
            Stop and tell me
          </button>
        )}
        <button className={onStop ? 'btn ghost' : 'btn'} disabled={!said} onClick={() => onSend(said)}>
          {onStop ? 'Send, and let it go on' : 'Reject and send'}
        </button>
        <button className="btn ghost" onClick={onCancel}>
          Cancel
        </button>
      </div>
    </div>
  )
}

// whatItWas is a request in one line, for a line about it once it's over.
const whatItWas = (r: ApprovalRequest): string => (r.described && r.summary ? r.summary : askedFor(r.title))

// DECIDED_BY_YOU is a decision of the person's own, in their words.
const DECIDED_BY_YOU: Record<string, string> = {
  allow_once: 'You allowed this once',
  allow_always: 'You allowed this from now on',
  reject_once: 'You rejected this',
  reject_always: 'You rejected this from now on',
}

// grantsSite says a yes covers the site for the rest of the task, as the question says,
// rather than this step alone.
const grantsSite = (c: Consequence | null | undefined): boolean => c?.grants === 'site'

// Decided is the line an answered request leaves. One the person gave, in omni's
// dialog or in this app, says so; what they said with a no is shown, as theirs.
function Decided({ request, decision }: { request: ApprovalRequest; decision: ApprovalDecision }) {
  const { subject } = request
  const allowed = decision.decision.startsWith('allow')
  const mine = decision.confirmed || deciderName(decision.by) === 'you'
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
            {mine && decision.stop && !allowed
              ? 'You stopped this'
              : decision.decision === 'allow_once' && grantsSite(subject.consequence)
                ? mine
                  ? 'You allowed this for the rest of the task'
                  : `Allowed for the rest of the task by ${deciderName(decision.by)}`
                : mine && DECIDED_BY_YOU[decision.decision]
                  ? DECIDED_BY_YOU[decision.decision]
                  : `${decisionLabel(decision.decision)} by ${deciderName(decision.by)}`}
            :{' '}
            <Marked text={whatItWas(request)} />
          </>
        )}
        {decision.message && (
          <>
            {' '}
            · {mine ? 'you said' : 'they said'} “<Marked text={decision.message} />”
          </>
        )}
      </span>
    </div>
  )
}

// useWholeAddress reads the whole address a step goes to, while its card is open.
// It reads the typed texts the log withholds the same way, for a step that shows them.
function useWholeAddress(c: Consequence | null | undefined, action: Action | null | undefined, open: boolean, read: ReadCapture | undefined, given: WholeAddresses | undefined): WholeState {
  const address = expectsAddress(c)
  const typed = expectsTyped(c, action)
  // The labels of the withheld texts, in order, as one key, so the effect below reruns
  // only when they change.
  const labels = typed > 0 ? (c?.values ?? []).filter(withheldTyped).map((v) => v.label).join('\n') : ''
  const expects = address || typed > 0
  const sha256 = c?.detail?.sha256
  const session = c?.detail?.session ?? undefined
  const [found, setFound] = useState<WholeAddresses>({ state: 'reading' })
  useEffect(() => {
    if (given || !open || !expects || !sha256 || !read) return
    return followWholeAddress(read, { sha256, session }, setFound, { address, typed, labels: labels ? labels.split('\n') : [] })
  }, [given, open, expects, address, typed, labels, sha256, session, read])
  if (!expects) return { state: 'none' }
  if (given) return given
  if (!sha256 || !read) return { state: 'unavailable' }
  return found
}

// ConsequenceFacts is what a browser step does, in omni's words, with its exact values
// drawn as values: a model wrote them, and a page may have.
function ConsequenceFacts({ consequence: c, whole }: { consequence: Consequence; whole: WholeState }) {
  const wholeTexts = whole.state === 'shown' ? (whole.typed ?? []) : []
  const typedWithheld = (c.values ?? []).filter(withheldTyped).length
  const facts: [string, string][] = [['Site', c.site]]
  // A download's link in another site's frame: that site offers the file.
  if (c.frame) facts.push(['From a link in a frame of', c.frame])
  if (c.inside) facts.push(['Inside a page of', c.inside])
  if (c.sendsTo) facts.push(['Sends to', c.sendsTo])
  // How many steps omni took on the site unasked, under the person's yes to it: what
  // those ticked, chose or typed may go with this send. A count in omni's words only.
  if (c.unasked) facts.push(['Done unasked', `${c.unasked} ${c.unasked === 1 ? 'step' : 'steps'} on this site earlier, under your yes to it`])
  facts.push(['Browser', c.browser])
  if (c.data) facts.push(['Data', c.data])
  facts.push(['Undo', c.undoText])
  // A yes that covers more than this step says so, in omni's words.
  if (c.grants === 'site') facts.push(['Covers', 'This site’s pages and links, ticking boxes and choosing options there, and typing your own words there, for the rest of this task. Other text, sending a form and downloading still ask.'])
  return (
    <div className="consequence">
      {facts.map(([label, text]) => (
        <div key={label}>
          <span className="label">{label}: </span>
          <Marked text={text} />
        </div>
      ))}
      {(c.values ?? []).map((v, i) => {
        // A text the log withholds, shown whole from what omni kept for the person.
        const typed = withheldTyped(v) ? wholeTexts[(c.values ?? []).slice(0, i).filter(withheldTyped).length] : undefined
        return (
          <div key={`v${i}`}>
            <div className="label">
              {valueLabel(v.label)}
              {typed && ', whole'}
            </div>
            <div className="cmd">
              <Marked text={typed ? typed.value : v.value} />
            </div>
          </div>
        )
      })}
      <WholeAddressView found={whole} typed={typedWithheld > 0 && wholeTexts.length === 0} />
    </div>
  )
}

const count = (n: number) => n.toLocaleString('en')

// WholeAddressView draws the whole addresses a step goes to, query and all, as plain
// text: React escapes it, and Marked shows a control or hidden character as a mark. A
// long one shows its two ends, with the rest a click away; where none can be shown,
// it says so, so the address above is never taken for all of it.
//
// typed says the step's typed text is read the same way and isn't shown yet: what
// can't be read is said of it too.
export function WholeAddressView({ found, typed = false }: { found: WholeState; typed?: boolean }) {
  const what = typed ? 'what it types' : 'what its query sends'
  switch (found.state) {
    case 'none':
      return null
    case 'reading':
      return <div className="label">{typed ? 'Reading what it types…' : 'Reading the whole address…'}</div>
    case 'unavailable':
      return <div className="label">{typed ? 'The typed text' : 'The whole address'} isn’t available to this client, so {what} isn’t shown.</div>
    case 'gone':
      return <div className="label">{typed ? 'The typed text' : 'The whole address'} is no longer kept, so {what} isn’t shown.</div>
    case 'mismatch':
      return <div className="label">{typed ? 'The typed text' : 'The whole address'} omni kept doesn’t match this request, so {what} isn’t shown.</div>
    case 'failed':
      return (
        <div className="label">
          {typed ? 'The typed text' : 'The whole address'} couldn’t be read (<Marked text={found.why} />), so {what} isn’t shown.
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

// ScheduleFacts are what a schedule agrees to: when it runs in words, and its prompt,
// check and timetable exactly, never folded. The title is the agent's, so it is
// called that.
function ScheduleFacts({ terms }: { terms: ScheduleTerms }) {
  return (
    <div className="consequence">
      {terms.title && <PartsView parts={[{ label: 'The agent calls it', text: terms.title }]} />}
      <div>
        <span className="label">Runs: </span>
        <Marked text={terms.when} />
      </div>
      {/* omni's own words for the rest of what a yes agrees to, which only the request's
          title said, and the card doesn't draw that where it shows a question. */}
      {[terms.where && terms.where.charAt(0).toUpperCase() + terms.where.slice(1) + '.', terms.limits, terms.watch, terms.awake].filter(Boolean).map((line) => (
        <div key={line}>{line}</div>
      ))}
      <PartsView parts={[{ label: 'What it asks the agent to do, exactly', text: terms.prompt }, ...(terms.check ? [{ label: 'The command it runs first to see whether to go on, exactly', text: terms.check }] : []), ...(terms.cron ? [{ label: 'Timetable, as written', text: terms.cron }] : [])]} />
    </div>
  )
}

// PartsView draws exact pieces of a call, each whole and marked under its label.
function PartsView({ parts }: { parts: Part[] }) {
  return (
    <div>
      {parts.map((p, i) => (
        <div key={i}>
          <div className="label">{p.label}</div>
          {p.text !== '' && (
            <div className="cmd">
              <MarkedLines text={p.text} />
            </div>
          )}
        </div>
      ))}
    </div>
  )
}

// trashPaths are the files a Trash call names, to list them. Only for a call omni could
// say, which is one it has already read strictly.
function trashPaths(command: string | null | undefined): string[] {
  try {
    const paths: unknown = (JSON.parse(command ?? '') as { paths?: unknown }).paths
    return Array.isArray(paths) && paths.every((p) => typeof p === 'string') ? (paths as string[]) : []
  } catch {
    return []
  }
}

// FOLD_LINES is how long a command gets before it folds, where it may.
const FOLD_LINES = 12

// Command is exactly what a step runs: a call's command as itself, then each other
// argument under its name, every value whole and marked.
function Command({ command, name, folds }: { command: string; name: string; folds: boolean }) {
  const args = useMemo(() => callArgs(command), [command])
  const { lines, lineCount } = useMemo(() => formatCommand(args ? args.command : command), [args, command])
  const shown = (
    <div className="cmd">
      <CommandLines lines={lines} />
    </div>
  )
  return (
    <div>
      <div className="label">
        {name} · {lineCount} {lineCount === 1 ? 'line' : 'lines'}
      </div>
      {folds && lineCount > FOLD_LINES ? (
        <details className="cmd-fold">
          <summary>Show all {lineCount} lines</summary>
          {shown}
        </details>
      ) : (
        shown
      )}
      {args?.others.map(([k, v]) => (
        <div key={k} className="arg">
          <span className="label">
            <Marked text={argLabel(k)} />:{' '}
          </span>
          <Marked text={v} />
        </div>
      ))}
    </div>
  )
}

// ARG_LABELS name a native call's arguments in words; any other is shown by its key.
const ARG_LABELS: Record<string, string> = {
  timeout_ms: 'Time limit (ms)',
  escalate: 'Asks for',
  justification: 'Reason given',
  description: 'Described as',
  background: 'In the background',
  tty: 'In a terminal',
  cwd: 'In the folder',
}
const argLabel = (k: string): string => ARG_LABELS[k] ?? k

