import { useEffect, useMemo, useRef, useState } from 'react'
import {
  type ApprovalRefusal,
  type Display,
  filesOf,
  isKind,
  type Item,
  type LogState,
  type Provisional,
  putBacks,
  type Row,
  type TranscriptView,
  unfinished,
  wordsOf,
} from '@ergonlabs/omni-client'
import { ApprovalCard } from './ApprovalCard'
import { decode, type ReadCapture } from './consequence'
import { SentFiles } from './Chips'
import { Copy } from './Copy'
import { baseName, checkWords } from './document'
import { Icon, type IconName, Spinner } from './Icon'
import { Markdown } from './Markdown'
import { Marked } from './Marked'
import { costWords, turnCost } from './money'
import { keyFix } from './keys'
import { type KeyFixApi, KeyFixRow } from './KeyFix'
import { FailureRow } from './Failure'
import { type McpApi, McpSignInRow } from './McpSignIn'
import { PeerCard } from './PeerCard'
import { TurnChanges } from './PutBack'
import type { PutBackApi } from './putBackApi'
import { SANDBOX_NOTE, SandboxNote } from './SandboxNote'
import { sentence } from './sentence'
import { isDelivery, type Senders, sendWord } from './peerMessage'
import { plainStep } from './plainStep'
import { toolDetail, type ToolDetail } from './toolDetail'
import type { Decide } from './useScenarioLog'

type Props = {
  display: Display
  log: LogState
  view: TranscriptView
  tainted: boolean
  refusal?: ApprovalRefusal | null
  state: string
  kind?: string // the session's, which names a wrapped agent
  stops?: boolean // whether a no can ask the agent to stop: a native session that is nobody's child
  senders?: Senders
  onDecide: Decide
  onTellWhy: () => void
  onTryAgain?: () => void
  mcp?: McpApi // undefined while the connection is down
  keyFix?: KeyFixApi
  onShowDocument?: (turn: string, path: string) => void // opens the document pane on it
  readCapture?: ReadCapture // a browser step's exact values, for its approval card
  // Putting back what a turn changed: a native session's only. Absent, a turn's
  // changes aren't shown apart; held says why it can't be done now.
  putBack?: { api?: PutBackApi; held?: string }
  found?: string // the item a search opened the session at, which starts open
}

export function DisplayRow(props: Props) {
  const { display: d } = props
  if (d.type === 'activity') return <ActivityGroup rows={d.rows} label={d.label} log={props.log} view={props.view} found={props.found} readCapture={props.readCapture} />
  return <ItemRow {...props} row={d.row} />
}

function Caret({ open }: { open: boolean }) {
  return (
    <span className={open ? 'caret open' : 'caret'}>
      <Icon name="chevronRight" size={10} />
    </span>
  )
}

function ActivityGroup({ rows, label, log, view, found, readCapture }: { rows: Row[]; label: string; log: LogState; view: TranscriptView; found?: string | undefined; readCapture?: ReadCapture | undefined }) {
  const [open, setOpen] = useState(() => rows.some((r) => r.item.id === found))
  // Failed steps folded away stay closed once the line is opened: it lists what was
  // tried, and each says why when asked.
  const folded = rows.every((r) => isKind(r.item, 'tool_call') && r.item.status === 'failed')
  return (
    <div className="tool-block">
      <button className="tool-row" aria-expanded={open} onClick={() => setOpen(!open)}>
        <span className="t">{label}</span>
        <Caret open={open} />
      </button>
      {open && (
        <div className="tool-nest">
          {rows.map((r) => (
            <ToolRow key={r.item.id} row={r} log={log} view={view} found={r.item.id === found} folded={folded} readCapture={readCapture} />
          ))}
        </div>
      )}
    </div>
  )
}

const TOOL_ICONS: Record<string, IconName> = {
  read: 'read',
  edit: 'edit',
  delete: 'trash',
  move: 'move',
  search: 'search',
  execute: 'terminal',
  think: 'think',
  fetch: 'globe',
}

// What a row says about how it ended. A finished tool says nothing, because most do.
function statusWord(status: string, notFinished: boolean): string | undefined {
  if (notFinished) return 'Not finished'
  switch (status) {
    case 'completed':
    case 'in_progress':
    case 'pending':
      return undefined
    case 'failed':
      return 'Failed'
    case 'cancelled':
      return 'Cancelled'
    case 'unknown':
      return 'May have run'
    default:
      return status
  }
}

// keptOutput is what a capture holds, as the call's output: a browser step's result
// is kept apart from the log, and the log only says how big it is.
function keptOutput(data: string): unknown {
  const text = decode(data)
  try {
    return JSON.parse(text) as unknown
  } catch {
    return text
  }
}

function ToolRow({ row, log, view, found, folded, readCapture }: { row: Row; log: LogState; view: TranscriptView; found?: boolean; folded?: boolean; readCapture?: ReadCapture | undefined }) {
  const { item } = row
  const [chosen, setChosen] = useState<boolean | undefined>(found || undefined)
  // A failed browser step's reason is in its capture. It is read once the row is
  // open, so the person sees why the step failed rather than the capture's size.
  const [kept, setKept] = useState<unknown>(undefined)
  const capture = isKind(item, 'tool_call') && item.status === 'failed' ? item.capture : undefined
  const detail = useMemo(
    () => (isKind(item, 'tool_call') ? toolDetail(item.rawInput, kept ?? item.rawOutput, plainStep(item.title) ? '' : item.title, item.tool) : undefined),
    [item, kept],
  )
  const failed = isKind(item, 'tool_call') && item.status === 'failed'
  const open = !!detail && (chosen ?? ((failed && !folded) || view === 'verbose'))
  useEffect(() => {
    if (!open || !capture?.session || !readCapture || kept !== undefined) return
    let live = true
    readCapture(capture.sha256, capture.session).then(
      (got) => live && got.data && setKept(keptOutput(got.data)),
      () => {},
    )
    return () => {
      live = false
    }
  }, [open, capture, readCapture, kept])
  if (!isKind(item, 'tool_call')) return null
  const notFinished = unfinished(log, item.status)
  const running = !notFinished && (item.status === 'in_progress' || item.status === 'pending')
  const sent = notFinished ? undefined : sendWord(item)
  const word = sent?.word ?? statusWord(item.status, notFinished)
  const diff = log.rows.find((r) => isKind(r.item, 'diff') && r.item.toolCallId === item.toolCallId)
  const change = diff && isKind(diff.item, 'diff') ? diff.item.changes?.[0] : undefined
  // A browser step that ended says what it did in omni's words ("Opened …"), so its
  // row reads that rather than what it was doing.
  const did = log.rows.find((r) => isKind(r.item, 'activity') && r.item.toolCallId === item.toolCallId)
  const asked = (item.rawInput as { command?: unknown } | null | undefined)?.command
  const plain = typeof asked === 'string' && asked === item.title ? plainStep(asked) : undefined
  const title = did && isKind(did.item, 'activity') && did.item.text ? did.item.text : (plain ?? item.title)
  const hasDetail = !!detail
  return (
    <div className="tool-block" data-item={item.id}>
      <button className={failed ? 'tool-row bad' : 'tool-row'} aria-expanded={hasDetail ? open : undefined} onClick={() => setChosen(!open)}>
        <span className="ico">{running ? <Spinner /> : <Icon name={item.tool === 'message' ? 'session' : (TOOL_ICONS[item.toolKind] ?? 'tool')} size={14} />}</span>
        <span className="t" title={title}>
          {title}
          {row.startedEarlier && <span className="earlier-tag"> started earlier</span>}
        </span>
        {change && <Stat added={change.added} removed={change.removed} />}
        {word && <span className={failed ? 'word bad' : sent ? 'word' : 'word warn'} title={sent?.why}>{word}</span>}
        {hasDetail && <Caret open={open} />}
      </button>
      {open && detail && <ToolOutput detail={detail} verbose={view === 'verbose'} input={item.rawInput} output={item.rawOutput} whole={found} />}
    </div>
  )
}

export function Stat({ added, removed }: { added?: number | null; removed?: number | null }) {
  return (
    <span className="stat">
      {!!added && <span className="add">+{added}</span>} {!!removed && <span className="del">−{removed}</span>}
    </span>
  )
}

const SHOWN_LINES = 300

function ToolOutput({ detail, verbose, input, output, whole }: { detail: ToolDetail; verbose: boolean; input: unknown; output: unknown; whole?: boolean | undefined }) {
  const [all, setAll] = useState(!!whole) // a match may be past the cut
  const lines = useMemo(() => detail.text?.split('\n') ?? [], [detail.text])
  const cut = !all && lines.length > SHOWN_LINES
  return (
    <div className="tool-out">
      {detail.command && <pre className="tool-command">{detail.command}</pre>}
      {detail.problem && <p className="tool-problem">{detail.problem}</p>}
      {detail.text && (
        <div className={lines.length > 14 ? 'tool-text long' : 'tool-text'}>
          <Copy text={detail.text} label="Copy output" />
          <pre>{cut ? lines.slice(0, SHOWN_LINES).join('\n') : detail.text}</pre>
          {cut && (
            <button className="link" onClick={() => setAll(true)}>
              Show all {lines.length} lines
            </button>
          )}
        </div>
      )}
      {detail.note && <p className="tool-note">{sentence(detail.note)}</p>}
      {detail.facts.length > 0 && <p className="tool-facts">{detail.facts.join(' · ')}</p>}
      {detail.rest !== undefined && <pre className="tool-raw">{detail.rest}</pre>}
      {verbose && <pre className="tool-raw">{JSON.stringify({ input, output }, null, 2)}</pre>}
    </div>
  )
}

const textOf = (content: { text?: string | null }[] | null | undefined): string =>
  (content ?? []).map((p) => p.text ?? '').join('')

// firstTaint is the reason of the first taint mark the loaded window holds: what made
// the session ask, in the daemon's words, naming what was read.
// backBefore is the files a put back has taken back to before this turn or an earlier
// one, so they are no longer as this turn left them.
function backBefore(log: LogState, turn: number): ReadonlySet<string> {
  const out = new Set<string>()
  for (const [path, at] of putBacks(log)) if (at <= turn) out.add(path)
  return out
}

function firstTaint(log: LogState): string | undefined {
  for (const r of log.rows) if (isKind(r.item, 'taint')) return r.item.reason
  return undefined
}

function ItemRow({ row, log, view, tainted, refusal, state, kind, stops, senders, onDecide, onTellWhy, onTryAgain, mcp, keyFix: fixer, onShowDocument, readCapture, putBack, found }: Props & { row: Row }) {
  const { item } = row
  if (isKind(item, 'tool_call')) return <ToolRow row={row} log={log} view={view} found={item.id === found} readCapture={readCapture} />
  if (isDelivery(item, log) && view !== 'verbose') return null
  if (isKind(item, 'user_message')) return <UserMessage item={item} />
  if (isKind(item, 'peer_message')) return <PeerCard item={item} row={row} log={log} sender={senders?.get(item.from)} state={state} />
  if (isKind(item, 'assistant_message')) {
    const quiet = item.phase === 'commentary'
    return (
      <div className={quiet ? 'msg quiet' : 'msg'}>
        <Markdown text={textOf(item.content)} />
      </div>
    )
  }
  if (isKind(item, 'reasoning')) return <Thought text={item.summary} open={view !== 'normal' || item.id === found} />
  if (isKind(item, 'approval_request')) {
    return (
      <ApprovalCard
        request={item}
        decision={log.decisions.get(item.approvalId)}
        tainted={tainted}
        taintWhy={tainted ? firstTaint(log) : undefined}
        refusal={refusal}
        onDecide={onDecide}
        onTellWhy={onTellWhy}
        readCapture={readCapture}
        stops={stops}
      />
    )
  }
  if (isKind(item, 'taint')) {
    return (
      <div className="line amber">
        <Icon name="shieldOff" size={14} />
        <span>
          {/* The reason names what was read, file names among it: drawn marked, as an approval's why is. */}
          Took in untrusted content: <Marked text={item.reason} /> (<Marked text={item.source} />)
        </span>
      </div>
    )
  }
  // Once a turn is over its last usage says what the turn cost. How full the context is
  // shows in the rail.
  if (isKind(item, 'usage')) {
    const cost = view === 'verbose' ? undefined : costWords(turnCost(log, row.turn))
    return cost ? <div className="turn-cost">This reply cost {cost}</div> : null
  }
  if (isKind(item, 'compaction')) {
    return (
      <div className="divider">
        <span>Earlier messages summarised</span>
      </div>
    )
  }
  if (isKind(item, 'folder_grant')) {
    return (
      <div className="line">
        <Icon name="folder" size={14} />
        <span>
          Given {item.access} access to <code>{item.path}</code>
        </span>
      </div>
    )
  }
  if (isKind(item, 'mcp_sign_in')) return <McpSignInRow item={item} log={log} mcp={mcp} />
  // A turn's own diff, at its end, is where what it did can be put back. A tool's is
  // shown on its tool row.
  if (isKind(item, 'diff') && putBack && !item.toolCallId && item.id.startsWith('diff:')) {
    return <TurnChanges turn={item.id.slice('diff:'.length)} files={item.changes ?? []} api={putBack.api} held={putBack.held} back={backBefore(log, row.turn)} />
  }
  if (isKind(item, 'diff')) return null
  if (isKind(item, 'document_check')) return <DocumentCheckRow item={item} onShow={onShowDocument} />
  if (isKind(item, 'todo')) return null // pinned under the latest message, and in the rail
  // A browser step's own record is folded into its tool row, which shows its words.
  if (isKind(item, 'activity')) return null
  if (isKind(item, 'notice') && item.code === SANDBOX_NOTE) return <SandboxNote id={item.id} log={log} kind={kind} />
  if (isKind(item, 'notice')) return <NoticeRow item={item} onTryAgain={onTryAgain} keyFix={fixer} />
  return <UnknownRow item={item} />
}

// DocumentCheckRow is omni's check of the Office files a turn changed, a line a file,
// each opening the document pane on it.
function DocumentCheckRow({ item, onShow }: { item: Extract<Item, { kind: 'document_check' }>; onShow?: (turn: string, path: string) => void }) {
  return (
    <div className="tool-block doc-check">
      {(item.files ?? []).map((f) => {
        const words = checkWords(f)
        return (
          <button key={f.path} className={words.tone === 'bad' ? 'tool-row bad' : 'tool-row'} disabled={!onShow} title={`Show ${f.path} in the document pane`} onClick={() => onShow?.(item.turn, f.path)}>
            <span className="ico">
              <Icon name={words.tone === 'bad' ? 'alert' : 'file'} size={14} />
            </span>
            <span className="t">
              Checked <code>{baseName(f.path)}</code>
            </span>
            <span className={words.tone === 'bad' ? 'chip-bad' : words.tone === 'ok' ? 'chip-ok' : ''}>{words.text}</span>
            {onShow && (
              <span className="caret">
                <Icon name="chevronRight" size={10} />
              </span>
            )}
          </button>
        )
      })}
    </div>
  )
}

function UserMessage({ item }: { item: Extract<Item, { kind: 'user_message' }> }) {
  if (item.source === 'human') {
    const files = filesOf(item.content)
    const words = wordsOf(item.content)
    return (
      <div className="you-row">
        {files.length > 0 && <SentFiles files={files} />}
        {words && (
          <div className="you">
            <span className="sr-only">You: </span>
            {words}
          </div>
        )}
      </div>
    )
  }
  return (
    <div className="not-you">
      <div className="who">From {item.source}</div>
      <div className="not-you-text">{textOf(item.content)}</div>
    </div>
  )
}

function Thought({ text, open: start }: { text: string; open: boolean }) {
  const [open, setOpen] = useState(start)
  return (
    <div className="tool-block">
      <button className="tool-row" aria-expanded={open} onClick={() => setOpen(!open)}>
        <span className="t">Thought</span>
        <Caret open={open} />
      </button>
      {open && <div className="msg quiet nested">{text}</div>}
    </div>
  )
}

function NoticeRow({ item, onTryAgain, keyFix: fixer }: { item: Extract<Item, { kind: 'notice' }>; onTryAgain?: () => void; keyFix?: KeyFixApi }) {
  const tone = item.level === 'error' ? 'line bad' : item.level === 'warn' ? 'line amber' : 'line'
  // Refused for a missing key: the daemon's words, and a way to add or enable one.
  if (item.failure) return <FailureRow text={item.text} failure={item.failure} tone={tone} onTryAgain={item.code === 'turn_failed' ? onTryAgain : undefined} keys={fixer} />
  const fix = keyFix(item)
  if (fix)
    return (
      <div className="key-fix-wrap">
        <div className={tone}>
          <Icon name="alert" size={14} />
          <span>{sentence(item.text)}</span>
        </div>
        <KeyFixRow fix={fix} api={fixer} />
      </div>
    )
  // A put back opens with a line for the person; the rest is for the model, and a fold.
  if (item.code === 'checkpoint_reverted' && item.text.includes('\n')) {
    const [first, ...rest] = item.text.split('\n')
    return <FoldedNotice tone={tone} first={first!} rest={rest.join('\n').trim()} />
  }
  return (
    <div className={tone}>
      {item.level === 'error' && <Icon name="alert" size={14} />}
      {item.level === 'warn' && <Icon name="info" size={14} />}
      <span>{sentence(item.text)}</span>
      {item.code === 'turn_failed' && onTryAgain && (
        <button className="btn small" onClick={onTryAgain}>
          Try again
        </button>
      )}
    </div>
  )
}

function FoldedNotice({ tone, first, rest }: { tone: string; first: string; rest: string }) {
  const [open, setOpen] = useState(false)
  return (
    <div className="key-fix-wrap">
      <div className={tone}>
        <Icon name="undo" size={14} />
        <span>{first}</span>
        {rest && (
          <button className="btn ghost small" aria-expanded={open} onClick={() => setOpen(!open)}>
            Details
          </button>
        )}
      </div>
      {open && <p className="msg quiet nested">{rest}</p>}
    </div>
  )
}

function UnknownRow({ item }: { item: Item }) {
  const [open, setOpen] = useState(false)
  return (
    <div className="tool-block">
      <button className="tool-row" aria-expanded={open} onClick={() => setOpen(!open)}>
        <span className="t">
          Unrecognised item: <code>{item.kind}</code>
        </span>
        <Caret open={open} />
      </button>
      {open && (
        <div className="tool-out">
          <pre className="tool-raw">{JSON.stringify(item, null, 2)}</pre>
        </div>
      )}
    </div>
  )
}

export function ProvisionalRow({ provisional, view }: { provisional: Provisional; view: TranscriptView }) {
  if (provisional.field === 'reasoning') {
    return view === 'normal' ? (
      <div className="tool-block">
        <div className="tool-row still">
          <span className="ico">
            <Spinner />
          </span>
          <span className="t">Thinking</span>
        </div>
      </div>
    ) : (
      <div className="msg quiet">{provisional.text}</div>
    )
  }
  return <StreamedText text={provisional.text} />
}

const PARSE_EVERY = 150 // ms, so a long reply can't stall typing (§4.5 of docs/design.md)

// settled splits streamed text where a paragraph ends, outside code and lists, so that
// the paragraphs already written can keep what was made of them. Only the last one is
// parsed again as the reply grows, which keeps a long reply as cheap as a short one.
export function settled(text: string): string[] {
  const chunks: string[] = []
  let start = 0
  let fence = ''
  let blank = false
  for (let at = 0; at < text.length; ) {
    let end = text.indexOf('\n', at)
    if (end < 0) end = text.length
    const line = text.slice(at, end)
    const mark = /^ {0,3}(`{3,}|~{3,})/.exec(line)?.[1]
    if (!fence && blank && line !== '' && !/^\s/.test(line) && !/^([-*+]|\d+[.)])(\s|$)/.test(line) && !/^\[[^\]]*\]:/.test(line)) {
      chunks.push(text.slice(start, at))
      start = at
    }
    if (fence) {
      if (mark && mark[0] === fence[0] && mark.length >= fence.length && line.trim() === mark) fence = ''
    } else if (mark) {
      fence = mark
    }
    blank = !fence && line.trim() === ''
    at = end + 1
  }
  chunks.push(text.slice(start))
  return chunks
}

// StreamedText reads as the finished message will, so nothing jumps when it arrives.
function StreamedText({ text }: { text: string }) {
  const latest = useRef(text)
  latest.current = text
  const [shown, setShown] = useState(text)
  useEffect(() => {
    const timer = setInterval(() => setShown(latest.current), PARSE_EVERY)
    return () => clearInterval(timer)
  }, [])
  const chunks = useMemo(() => settled(shown), [shown])
  return (
    <div className="msg preview">
      {chunks.map((chunk, i) => (
        <Markdown key={i} text={chunk} />
      ))}
    </div>
  )
}
