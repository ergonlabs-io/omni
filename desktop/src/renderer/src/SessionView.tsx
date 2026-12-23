import { type ReactNode, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { Scenario } from '../../fixtures'
import {
  type ChangedFile,
  display,
  enforcementLabel,
  isKind,
  liveTool,
  newMsgId,
  type LogState,
  type Session,
  sessionLabel,
  stateOf,
  type StatusResult,
  type TodoStep,
  type TranscriptView,
  wordsOf,
} from '@ergonlabs/omni-client'
import { askedFor } from './approvalWords'
import type { BrowserApi, OtherSession } from './browser'
import { BrowserPane } from './BrowserPane'
import { type ModelApi, ModelMenu } from './ModelMenu'
import { canStop, Composer } from './Composer'
import { DiffView } from './DiffView'
import { type DocumentApi, documentsIn } from './document'
import { DocumentPane } from './DocumentPane'
import { copyText } from './clipboard'
import { runAgain } from './runAgain'
import { found, type Target } from './found'
import { FAILED, Icon, type IconName, StateMark } from './Icon'
import { lastModel } from './lastModel'
import { costWords } from './money'
import { Menu, type MenuEntry } from './Menu'
import type { KeyFixApi } from './KeyFix'
import { PasswordAsks } from './PasswordAsk'
import type { PutBackApi } from './putBackApi'
import type { PasswordApi } from './passwords'
import type { McpApi } from './McpSignIn'
import { sessionProblem } from './readiness'
import { DisplayRow, ProvisionalRow, Stat } from './Rows'
import { SetupNote } from './Setup'
import { ForceStop } from './ForceStop'
import type { StopOutcome } from './stopOutcome'
import { sentence } from './sentence'
import { type AttachApi, type Chip, useAttachments } from './useAttachments'
import { changeSummary } from './changeWords'
import type { ReadCapture } from './consequence'
import type { Decide } from './useScenarioLog'
import { DEFAULT_VIEW, load, type Panes } from './useView'
import { wrappedWhere } from './wrappedWhere'

export type SessionModel = Pick<Scenario, 'project' | 'session' | 'failed' | 'problem' | 'senders' | 'earlier' | 'pausedUntil'> & { chips?: Chip[]; dropping?: boolean; stuckStop?: boolean; spent?: number | undefined }

export type Actions = {
  send: (text: string, clientMsgId: string, files: string[]) => Promise<void>
  attach?: AttachApi
  stop: () => Promise<void>
  resume: () => Promise<void>
  retry: () => Promise<void> // runs a failed turn again, with no new message
  forceStop: (pid: number) => Promise<void>
  // The daemon's own stop (as `omni stop`): ends the turn without asking the model.
  forceStopTurn: () => Promise<StopOutcome>
  decide: Decide
  mcp?: McpApi
  keyFix?: KeyFixApi // a way to add or enable a key, for a session refused without one
  earlier?: () => Promise<void> // loads more history in front of the transcript
  browser?: BrowserApi // the session's browser, for the pane
  passwords?: PasswordApi // a PDF's password, asked of the person
  document?: DocumentApi // the Office files its turns changed, for the pane
  models?: ModelApi // the composer's model menu
  readCapture?: ReadCapture // a capture the session's log names, such as a browser step's exact values
  putBack?: PutBackApi // putting back what a turn changed, for a native session
  // Another session by its ID, as the person knows it: its name, and a way to open it.
  // For the browser pane, whose browser another session in the project may hold.
  otherSession?: (id: string) => OtherSession | undefined
}

type Props = {
  model: SessionModel
  log: LogState // settled: streamed text comes separately
  streaming: LogState['provisional']
  actions: Actions
  files: ChangedFile[]
  diffPath?: string // the file open over the transcript
  onDiffPath: (path: string | undefined) => void
  active?: boolean // false while it's kept warm behind another session
  keys?: boolean
  offline?: boolean
  rail?: ReactNode
  panes?: Panes
  status?: StatusResult
  stopping?: boolean // a stop was asked for and the turn is still open
  target?: Target | undefined // the entry a search opened the session at
  far?: Far | undefined // that entry is too far back to load unasked
}

export type Far = { entries: number; loading: boolean; load: () => void }

const VIEWS: TranscriptView[] = ['normal', 'thinking', 'verbose']

export function SessionView({ model, log, streaming, actions, files, diffPath, onDiffPath, active = true, keys = true, offline, rail, panes, status, stopping, target, far }: Props) {
  const { session } = model
  const [view, setView] = useState<TranscriptView>(() => load<TranscriptView>(DEFAULT_VIEW, 'normal'))
  const composer = useRef<HTMLTextAreaElement>(null)
  const [refill, setRefill] = useState<string>()
  const state = model.failed ? { ...stateOf(session), word: 'Last turn failed', tone: 'danger' as const } : stateOf(session)
  const mark = model.failed ? FAILED : stateOf(session)
  const rows = useMemo(() => display(log, view), [log, view])
  const open = session.state === 'running' || session.state === 'requires_action'
  // A restart leaves a turn for a person, because carrying on costs money. A reply
  // that was only cut off is also "stopped", but its turn is over.
  const stopped = session.state === 'idle' && session.lastTurn?.outcome === 'stopped' && log.turnOpen
  // A file put back since no longer adds or takes away anything.
  const added = files.reduce((n, f) => n + (f.putBack ? 0 : f.added), 0)
  const removed = files.reduce((n, f) => n + (f.putBack ? 0 : f.removed), 0)
  const todo = useMemo(() => latestTodo(log), [log])
  const lastSent = useMemo(() => lastMessage(log), [log])
  const answered = useMemo(() => log.rows.some((r) => isKind(r.item, 'assistant_message')), [log])
  // The daemon says so before a turn can fail, and looks again on every run, so this
  // goes by itself once someone mends it.
  const problem = sessionProblem(session, status, answered)
  const loading = log.rows.length === 0 && session.lastSeq > 0 && !model.problem
  const blank = log.rows.length === 0 && session.lastSeq === 0 && !problem

  useBrowserOpensItself(log, active, panes, !!actions.browser, log.cursor >= session.lastSeq)

  const shownDocuments = actions.document?.shownDocuments
  const documents = useMemo(() => shownDocuments ?? documentsIn(log), [log, shownDocuments])
  const [docTarget, setDocTarget] = useState<{ turn: string; path: string }>()
  const showDocument = panes?.showDocument
  const onShowDocument = useCallback(
    (turn: string, path: string) => {
      setDocTarget({ turn, path })
      showDocument?.(true)
    },
    [showDocument],
  )

  // From Changes: the latest turn that changed this document, in the document view.
  const openDocumentAt = useMemo(() => {
    if (!actions.document || !showDocument) return undefined
    return (path: string) => {
      const doc = documents.find((d) => d.path === path)
      if (!doc) return
      onDiffPath(undefined)
      onShowDocument(doc.turn, path)
    }
  }, [actions.document, showDocument, documents, onDiffPath, onShowDocument])

  const pending = useMemo(() => waiting(log), [log])
  const pendingWord = pending && isKind(pending.item, 'approval_request') && pending.item.subject.type === 'ask' ? 'Needs your answer' : 'Needs your approval'
  const { scroller, paused, onScroll, jump, follow, page, show } = useFollow(rows, streaming, pending, active)
  const history = useEarlier(scroller, log.windowStart, log.cursor >= session.lastSeq, actions.earlier, model.earlier, active, !!offline)

  // The row a search opened the session at, gone to once, when it has loaded.
  const match = useMemo(() => (target ? found(rows, log, target) : undefined), [rows, log, target])
  const shownTarget = useRef<Target>(undefined)
  useLayoutEffect(() => {
    if (!active || !match || shownTarget.current === target) return
    const el = scroller.current?.querySelector('[data-found]')
    if (!el) return
    shownTarget.current = target
    show(el)
  }, [active, match, target, scroller, show])

  // Opening a session is to read it or to type in it, and the keys for both work from here.
  const typeHere = () => composer.current?.focus()
  useEffect(() => {
    if (active && keys && diffPath === undefined) typeHere()
    // Only for arriving, not for a diff closing, which says so itself.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [active, keys])

  // Answering and sending are both you coming back to the end, so the view comes too. The
  // card you were on goes, and focus would go with it.
  const decide: Decide = (approvalId, decision, response, message, stop) => {
    actions.decide(approvalId, decision, response, message, stop)
    follow()
    typeHere()
  }
  const send: Actions['send'] = async (text, clientMsgId, files) => {
    await actions.send(text, clientMsgId, files)
    follow()
  }
  const attachments = useAttachments(actions.attach, model.chips)
  const [dropping, setDropping] = useState(model.dropping ?? false)
  const takesFiles = session.state !== 'ended' && session.state !== 'unknown' && !session.stuckWriter && !offline
  const isFiles = (e: React.DragEvent) => takesFiles && e.dataTransfer.types.includes('Files')
  const tellWhy = typeHere
  const tryAgain = () => {
    const put = () => {
      setRefill(lastSent ?? '')
      typeHere()
    }
    runAgain({ native: session.kind === 'native', open: takesFiles, last: lastSent, retry: actions.retry, resend: (text) => send(text, newMsgId(), []), follow, put })
  }

  // What rows act through changes every draw, and this list mustn't.
  const acts = useRef({ decide, tellWhy, tryAgain })
  acts.current = { decide, tellWhy, tryAgain }
  const failed = model.failed
  const { tainted, approvalRefused: refusal, state: sessionState } = session
  // Only a native session keeps checkpoints. A turn still running is still changing
  // what would be put back, and the daemon refuses then, so the buttons wait.
  const native = session.kind === 'native'
  // Only omni's own loop can be held to a stop, and a child's would leave its parent
  // to try again: the daemon takes one only here.
  const stops = native && !session.parent
  const putBackApi = actions.putBack
  const putBack = useMemo(() => {
    if (!native) return undefined
    const held = offline ? 'Reconnecting, so nothing can be put back yet.' : open || log.turnOpen ? 'omni is still working. You can put things back once this turn ends.' : undefined
    return { api: offline ? undefined : putBackApi, held }
  }, [native, offline, open, log.turnOpen, putBackApi])
  const transcript = useMemo(() => {
    const onDecide: Decide = (...args) => acts.current.decide(...args)
    const onTellWhy = () => acts.current.tellWhy()
    const onTryAgain = failed ? () => acts.current.tryAgain() : undefined
    return rows.map((d, i) => {
      const key = d.type === 'row' ? d.row.item.id : `activity:${i}`
      const row = (
        <DisplayRow
          key={key}
          found={match?.at === i ? match.item : undefined}
          display={d}
          log={log}
          view={view}
          tainted={tainted}
          refusal={refusal}
          state={sessionState}
          kind={session.kind}
          stops={stops}
          senders={model.senders}
          onDecide={onDecide}
          onTellWhy={onTellWhy}
          onTryAgain={onTryAgain}
          mcp={actions.mcp}
          keyFix={actions.keyFix}
          onShowDocument={panes ? onShowDocument : undefined}
          readCapture={actions.readCapture}
          putBack={putBack}
        />
      )
      return match?.at === i ? (
        <div key={key} className="found" data-found="">
          {row}
        </div>
      ) : (
        row
      )
    })
  }, [rows, log, view, tainted, refusal, sessionState, session.kind, stops, model.senders, failed, actions.mcp, actions.keyFix, panes, onShowDocument, actions.readCapture, putBack, match])

  const [forcing, setForcing] = useState(false)
  const canForce = canStop(session) && !offline
  // The panel stays while it shows what happened, even once the turn is over.
  const copyId = () => void copyText(session.id).catch(() => {})
  const showChanges = () => onDiffPath(files[0]?.path)
  const menu: MenuEntry[] = [
    { type: 'heading', label: 'Transcript' },
    ...VIEWS.map((v): MenuEntry => ({ type: 'item', label: v[0]?.toUpperCase() + v.slice(1), checked: v === view, onSelect: () => setView(v) })),
    { type: 'separator' },
    ...(files.length > 0 ? [{ type: 'item', label: 'Show changes', hint: '⌘⇧D', onSelect: showChanges } as MenuEntry] : []),
    ...(canForce || forcing ? [{ type: 'item', label: 'Force stop…', onSelect: () => setForcing(true) } as MenuEntry] : []),
    { type: 'item', label: 'Copy session ID', onSelect: copyId },
  ]

  return (
    <div
      className="session"
      onDragOver={(e) => {
        if (!isFiles(e)) return
        e.preventDefault()
        // A session that takes no message takes no file to go with one.
        if (session.inputRefused) e.dataTransfer.dropEffect = 'none'
        else setDropping(true)
      }}
      onDragLeave={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget as Node | null)) setDropping(false)
      }}
      onDrop={(e) => {
        if (!isFiles(e)) return
        e.preventDefault()
        setDropping(false)
        if (!session.inputRefused) attachments.add(e.dataTransfer.files)
      }}
    >
      {dropping && (
        <div className="drop-veil" aria-hidden>
          <span>Drop files to attach them</span>
        </div>
      )}
      <header className={panes && !panes.sidebar ? 'bar no-side' : 'bar'}>
        {panes && !panes.sidebar && (
          <button className="icon-btn" aria-label="Show the sidebar" title="Show the sidebar  ⌘B" onClick={panes.toggleSidebar}>
            <Icon name="panelLeft" />
          </button>
        )}
        <StateMark state={mark} />
        <Menu
          label="Session menu"
          title={`${model.project} / ${sessionLabel(session)}`}
          trigger={
            <>
              <span className="bar-title">{sessionLabel(session)}</span>
              <Icon name="chevronDown" size={12} />
            </>
          }
          entries={menu}
        />
        {(state.tone === 'needs' || state.tone === 'danger') && <span className={`bar-state ${state.tone}`}>{state.word}</span>}
        {panes && (
          <div className="bar-acts">
            {actions.document && (documents.length > 0 || panes.document) && (
              <button className={panes.document ? 'icon-btn on' : 'icon-btn'} aria-label="Show or hide the document" aria-pressed={panes.document} title="Document  ⌘⇧E" onClick={panes.toggleDocument}>
                <Icon name="file" />
              </button>
            )}
            {actions.browser && (
              <button className={panes.browser ? 'icon-btn on' : 'icon-btn'} aria-label="Show or hide the browser" aria-pressed={panes.browser} title="Browser  ⌘⇧B" onClick={panes.toggleBrowser}>
                <Icon name="globe" />
              </button>
            )}
            <button className={panes.rail ? 'icon-btn on' : 'icon-btn'} aria-label="Show or hide details" aria-pressed={panes.rail} title="Details  ⌘\\" onClick={panes.toggleRail}>
              <Icon name="panelRight" />
            </button>
          </div>
        )}
      </header>

      {session.tainted && (
        <Banner tone="amber" icon="shieldOff">
          This session read untrusted content. Tools may need approval.
        </Banner>
      )}
      {offline && (
        <Banner tone="amber" icon="plug">
          Reconnecting…
        </Banner>
      )}
      {far && <FarMatch far={far} offline={!!offline} />}
      {model.problem && (
        <Banner tone="red" icon="alert">
          {sentence(model.problem)}
        </Banner>
      )}

      <div className="session-main">
        <main className="main">
          <div className="body">
            {/* A log would read out every streamed word, so what needs you has its own line. */}
            <section ref={scroller} className="log" role="log" aria-live="off" aria-label="Session transcript" tabIndex={0} onScroll={(e) => {
              onScroll()
              if (e.currentTarget.scrollTop < NEAR_TOP) history.load()
            }}>
              <div className="col">
                {log.windowStart > 0 && <Earlier history={history} before={log.windowStart} offline={!!offline} />}
                {loading && <Skeleton />}
                {blank && (
                  <div className="col-empty">
                    <p>Nothing here yet.</p>
                    <p>{wrappedWhere(session) === 'terminal' ? 'It’s running in your terminal, and what happens there shows up here.' : wrappedWhere(session) === 'exited' ? 'It exited before anything was written here.' : <>Tell {sessionLabel(session)} what to do, and it’ll start in {model.project}.</>}</p>
                  </div>
                )}
                {transcript}
                {streaming.map((p) => (
                  <ProvisionalRow key={`${p.itemId}:${p.field}`} provisional={p} view={view} />
                ))}
                {!log.turnOpen && files.length > 0 && (
                  <div className="tool-block turn-end">
                    <button className="tool-row" onClick={showChanges}>
                      <span className="ico">
                        <Icon name="diff" size={14} />
                      </span>
                      <span className="t">{changeSummary(files)}</span>
                      <Stat added={added} removed={removed} />
                      <span className="caret">
                        <Icon name="chevronRight" size={10} />
                      </span>
                    </button>
                  </div>
                )}
                {todo && open && <TodoCard steps={todo} />}
              </div>
            </section>

            <div className="comp">
              <div className="sr-only" role="status">
                {active && pending && isKind(pending.item, 'approval_request') ? `${pendingWord}: ${askedFor(pending.item.title)}` : history.state === 'loading' ? 'Loading earlier history' : ''}
              </div>
              {paused && (
                <button className={pending ? 'pill needs' : 'pill'} onClick={jump}>
                  <Icon name="arrowDown" size={12} />
                  {pending ? pendingWord : 'Jump to latest'}
                </button>
              )}
              <div className="comp-col">
                {problem && <SetupNote problem={problem} />}
                {session.state === 'running' && !session.stuckWriter && <StatusLine log={log} streaming={streaming} session={session} todo={todo} />}
                {stopped && (
                  <div className="strip amber">
                    <StateMark state={{ glyph: '●', word: 'Stopped', tone: 'needs' }} />
                    <span>This turn stopped when omni did. Nothing runs until you say so.</span>
                    <button className="btn small" disabled={offline} onClick={() => void actions.resume().catch(() => {})}>
                      Continue
                    </button>
                  </div>
                )}
                {forcing && <ForceStop run={actions.forceStopTurn} offline={offline} onClose={() => setForcing(false)} />}
                <PasswordAsks rows={log.rows} api={actions.passwords} offline={offline} />
                <Composer ref={composer} session={session} stopping={stopping} stuckAlready={model.stuckStop} refill={refill} actions={{ ...actions, send }} attachments={attachments} offline={offline} lastSent={lastSent} onPage={page} onForceStop={forcing ? undefined : () => setForcing(true)} />
                <ComposerFacts session={session} spent={'spent' in model ? model.spent : session.spend?.usd} model={lastModel(log, session.model)} models={actions.models} offline={offline} />
              </div>
            </div>
          </div>
        </main>
        {panes?.browser && actions.browser && active ? (
          <BrowserPane
            api={actions.browser}
            offline={offline}
            over={panes.browserOver}
            width={panes.browserWidth}
            onWidth={panes.setBrowserWidth}
            onClose={panes.toggleBrowser}
            onStop={actions.stop}
            canStop={canStop(session) && !offline}
            onShowApproval={jump}
            holder={actions.otherSession}
          />
        ) : panes?.document && actions.document && active ? (
          <DocumentPane
            api={actions.document}
            documents={documents}
            target={docTarget}
            onTarget={setDocTarget}
            offline={offline}
            over={panes.documentOver}
            width={panes.documentWidth}
            onWidth={panes.setDocumentWidth}
            onClose={panes.toggleDocument}
          />
        ) : (
          rail
        )}
        {/* Over the rail too: code needs the width, and the file list moves into its header. */}
        {diffPath !== undefined && (
          <DiffView
            files={files}
            path={diffPath}
            onPath={onDiffPath}
            onClose={() => {
              onDiffPath(undefined)
              typeHere()
            }}
            active={active && keys}
            onOpenDocument={openDocumentAt}
          />
        )}
      </div>
    </div>
  )
}

// FarMatch says why a search's result isn't on screen, and loads it when asked.
export function FarMatch({ far, offline }: { far: Far; offline: boolean }) {
  return (
    <Banner tone="amber" icon="search">
      {far.loading ? (
        'Loading up to what you searched for…'
      ) : (
        <>
          What you searched for is {far.entries.toLocaleString()} entries before what’s shown.{' '}
          <button className="btn small ghost" disabled={offline} onClick={far.load}>
            Load up to it
          </button>
        </>
      )}
    </Banner>
  )
}

function Banner({ tone, icon, children }: { tone: 'amber' | 'red'; icon: IconName; children: ReactNode }) {
  return (
    <div className={`banner ${tone}`}>
      <Icon name={icon} size={14} />
      <span>{children}</span>
    </div>
  )
}

function Skeleton() {
  return (
    <div className="skeleton" aria-label="Loading the transcript">
      <span style={{ width: '38%', marginLeft: 'auto' }} />
      <span style={{ width: '92%' }} />
      <span style={{ width: '78%' }} />
      <span style={{ width: '56%' }} />
    </div>
  )
}

// The facts under the composer. The model is a menu where the daemon can switch it
// (session.setModel); the policy is read-only.
function ComposerFacts({ session, spent, model, models, offline }: { session: Session; spent: number | null | undefined; model: string | undefined; models?: ModelApi; offline?: boolean }) {
  const enforced = session.folderEnforcement === 'sandbox'
  const where = wrappedWhere(session)
  const cost = costWords(spent)
  return (
    <div className="facts">
      {cost && <span title="What this session has cost, at the model’s list price">{sentence(cost)} so far</span>}
      {where === 'terminal' && <span>Terminal</span>}
      {where === 'exited' && <span>Exited</span>}
      <span className={enforced ? undefined : 'warn'} title={enforced ? undefined : 'Only as strong as the agent’s own controls'}>
        {sentence(enforcementLabel(session.folderEnforcement))}
      </span>
      <ModelMenu session={session} shown={model} api={models} offline={offline} />
    </div>
  )
}

const STEP_MARKS: Record<string, Parameters<typeof StateMark>[0]['state']> = {
  completed: { glyph: '✓', word: 'Done', tone: 'muted' },
  in_progress: { glyph: '◐', word: 'In progress', tone: 'run' },
}
const STEP_WAITING = { glyph: '?', word: 'Not started', tone: 'muted' } as const

export function TodoCard({ steps, flat }: { steps: TodoStep[]; flat?: boolean }) {
  return (
    <ol className={flat ? 'todo flat' : 'todo'} aria-label="Plan">
      {steps.map((step, i) => (
        <li key={i} className={step.status === 'completed' ? 'done' : undefined}>
          <StateMark state={STEP_MARKS[step.status] ?? STEP_WAITING} />
          <span>{step.text}</span>
        </li>
      ))}
    </ol>
  )
}

// A clock for one line, so the rest of the session doesn't draw every second.
function useNow(on: boolean): number {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    if (!on) return
    const timer = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(timer)
  }, [on])
  return now
}

function duration(ms: number): string {
  const s = Math.max(0, Math.floor(ms / 1000))
  if (s < 60) return `${s}s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m}m ${s % 60}s`
  return `${Math.floor(m / 60)}h ${m % 60}m`
}

const QUIET_AFTER = 60_000

// The only place elapsed time ticks (§4.5 of docs/design.md). While a card is waiting it
// steps aside: the header, the card and the pill already say so.
function StatusLine({ log, streaming, session, todo }: { log: LogState; streaming: LogState['provisional']; session: Session; todo: TodoStep[] | undefined }) {
  const now = useNow(true)
  const moved = useRef(Date.now())
  useEffect(() => {
    moved.current = Date.now()
  }, [log, streaming])
  const started = useMemo(() => log.rows.findLast((r) => isKind(r.item, 'notice') && r.item.code === 'turn_started')?.emittedAtMs, [log])
  const retrying = useMemo(() => {
    const last = log.rows.at(-1)?.item
    return last !== undefined && isKind(last, 'notice') && last.code === 'model_retry' ? (last.failure ? sentence(last.text) : 'Retrying…') : undefined
  }, [log])
  const step = todo?.find((s) => s.status === 'in_progress')?.text
  const quiet = now - moved.current
  const words = retrying ?? (quiet > QUIET_AFTER ? `No activity for ${duration(quiet)}` : (liveTool(log) ?? step ?? 'Working'))
  return (
    <div className="strip" role="status">
      <StateMark state={stateOf(session)} />
      <span className="strip-text" title={words}>
        {words}
      </span>
      {started !== undefined && <span className="strip-time">{duration(now - started)}</span>}
    </div>
  )
}

function lastMessage(log: LogState): string | undefined {
  const last = log.rows.flatMap((r) => (isKind(r.item, 'user_message') && r.item.source === 'human' ? [r.item] : [])).at(-1)
  return last && (wordsOf(last.content) || undefined)
}

function latestTodo(log: LogState): TodoStep[] | undefined {
  const row = log.rows.findLast((r) => isKind(r.item, 'todo'))
  return row && isKind(row.item, 'todo') ? (row.item.steps ?? undefined) : undefined
}

// waiting is the newest request nobody has answered.
function waiting(log: LogState): LogState['rows'][number] | undefined {
  return log.rows.findLast((r) => isKind(r.item, 'approval_request') && !log.decisions.has(r.item.approvalId))
}

const NEAR_TOP = 1200 // pixels from the top where the next stretch of history starts to load, before you reach it

type EarlierState = 'idle' | 'loading' | 'failed'

// useEarlier loads history in front of the transcript when you come near its top, and
// holds the row you were reading where it is as the new ones arrive above it. The log
// decides how much to read. This only asks, and says how that's going.
function useEarlier(scroller: React.RefObject<HTMLElement | null>, windowStart: number, caughtUp: boolean, load: (() => Promise<void>) | undefined, initial: EarlierState | undefined, active: boolean, offline: boolean) {
  const [state, setState] = useState<EarlierState>(initial ?? 'idle')
  const [why, setWhy] = useState<string>()
  const busy = useRef(initial === 'loading')
  const place = useRef<{ row: Element; top: number }>(undefined)
  const seen = useRef(windowStart)

  // The last render before the rows land is the last chance to see where things were.
  if (windowStart < seen.current && !place.current) place.current = readingAt(scroller.current)
  useLayoutEffect(() => {
    seen.current = windowStart
    const held = place.current
    place.current = undefined
    const el = scroller.current
    if (!held || !el || !held.row.isConnected) return
    el.scrollTop += held.row.getBoundingClientRect().top - held.top
  }, [windowStart, scroller])

  const loader = useRef(load)
  loader.current = load
  const ask = useCallback(() => {
    if (!loader.current || busy.current) return
    busy.current = true
    setState('loading')
    loader.current().then(
      () => {
        busy.current = false
        setState('idle')
      },
      (e: unknown) => {
        busy.current = false
        setWhy(e instanceof Error ? e.message : String(e))
        setState('failed')
      },
    )
  }, [])

  // Nothing loads before the end of the log is on screen, since opening a session is
  // for reading its end. A reconnect is the time to try a failure again, and a view too
  // short to scroll has no scrolling to come near the top with.
  const wasOffline = useRef(offline)
  useEffect(() => {
    if (wasOffline.current && !offline) setState((s) => (s === 'failed' ? 'idle' : s))
    wasOffline.current = offline
  }, [offline])
  useEffect(() => {
    const el = scroller.current
    if (active && caughtUp && windowStart > 0 && state === 'idle' && el && el.clientHeight > 0 && el.scrollTop < NEAR_TOP) ask()
  }, [active, caughtUp, windowStart, state, ask, scroller])

  return { state, why, load: () => state === 'idle' && caughtUp && ask(), retry: ask }
}

// readingAt is the first row you can see and where it sits, found by halving, so a
// transcript of thousands costs a few reads.
function readingAt(el: HTMLElement | null): { row: Element; top: number } | undefined {
  const col = el?.firstElementChild
  if (!el || !col || el.clientHeight === 0) return undefined
  const edge = el.getBoundingClientRect().top
  // The note about what isn't loaded comes first, and it's the rows that mustn't move.
  let lo = col.firstElementChild?.classList.contains('earlier') ? 1 : 0
  let hi = col.children.length - 1
  while (lo < hi) {
    const mid = (lo + hi) >> 1
    if ((col.children[mid] as Element).getBoundingClientRect().bottom > edge) hi = mid
    else lo = mid + 1
  }
  const row = col.children[lo]
  return row && { row, top: row.getBoundingClientRect().top }
}

function Earlier({ history, before, offline }: { history: ReturnType<typeof useEarlier>; before: number; offline: boolean }) {
  const count = `${(before - 1).toLocaleString()} earlier ${before - 1 === 1 ? 'entry' : 'entries'}`
  return (
    <div className="earlier" aria-busy={history.state === 'loading'}>
      {history.state === 'loading' && <span>Loading earlier history…</span>}
      {history.state === 'idle' && (
        <>
          <span>{count} not loaded</span>
          <button className="btn small ghost" disabled={offline} onClick={history.retry}>
            Load earlier
          </button>
        </>
      )}
      {history.state === 'failed' && (
        <>
          <span>{offline ? 'Reconnecting, so earlier history can’t load.' : `Couldn’t load earlier history${history.why ? `: ${sentence(history.why)}` : '.'}`}</span>
          <button className="btn small ghost" disabled={offline} onClick={history.retry}>
            Try again
          </button>
        </>
      )}
    </div>
  )
}

const AT_BOTTOM = 40 // pixels, so a stray wheel tick doesn't stop the view following
const CARD = '.card' // an approval or a question: both wait for you, and both are read here

// useFollow sticks the view to the bottom while you're there. A card that arrives
// while you watch stops it, so nothing slides under the pointer (§5 of docs/design.md).
function useFollow(rows: unknown, streaming: unknown, pending: LogState['rows'][number] | undefined, active: boolean) {
  const scroller = useRef<HTMLElement>(null)
  const following = useRef(true)
  const opened = useRef(Date.now())
  const seen = useRef<string>(undefined)
  const showing = useRef(false)
  const [paused, setPaused] = useState(false)

  const toBottom = useCallback(() => {
    const el = scroller.current
    if (el) el.scrollTop = el.scrollHeight
  }, [])
  const toCard = useCallback(() => {
    const el = scroller.current
    const card = el?.querySelector(CARD)
    if (el && card) el.scrollTop += card.getBoundingClientRect().top - el.getBoundingClientRect().top - 12
    return !!card
  }, [])

  // The pill is there to reach a card, so it stays away from one you can already read.
  const cardInView = useCallback(() => {
    const el = scroller.current
    const card = el?.querySelector(CARD)
    return !!el && !!card && card.getBoundingClientRect().bottom <= el.getBoundingClientRect().bottom
  }, [])

  useLayoutEffect(() => {
    // A warm session has no height, so it catches up when it comes to the front.
    if (!active) {
      showing.current = false
      return
    }
    if (!showing.current) {
      showing.current = true
      opened.current = Date.now()
    }
    const id = pending?.item.id
    if (id && id !== seen.current) {
      seen.current = id
      following.current = false
      // One from before you opened this is why you came, so go to it.
      if (pending.emittedAtMs < opened.current) toCard()
      else setPaused(!cardInView())
      return
    }
    if (following.current) toBottom()
  }, [rows, streaming, pending, active, toBottom, toCard, cardInView])

  // A smaller window or a taller composer shrinks the view from below, and you stay at the end.
  useEffect(() => {
    const el = scroller.current
    if (!el) return
    const watch = new ResizeObserver(() => {
      if (following.current && !el.closest('[hidden]')) toBottom()
    })
    watch.observe(el)
    return () => watch.disconnect()
  }, [toBottom])

  const onScroll = () => {
    const el = scroller.current
    if (!el) return
    const near = el.scrollHeight - el.scrollTop - el.clientHeight < AT_BOTTOM
    following.current = near
    setPaused(!near)
  }
  const jump = () => {
    if (!toCard()) toBottom()
  }
  const follow = useCallback(() => {
    following.current = true
    setPaused(false)
    toBottom()
  }, [toBottom])
  const page = useCallback((direction: 1 | -1) => {
    const el = scroller.current
    if (el) el.scrollTop += direction * (el.clientHeight - 48)
  }, [])
  // Going to a row somewhere above stops the view following, as scrolling there would.
  const show = useCallback((row: Element) => {
    const el = scroller.current
    if (!el) return
    el.scrollTop += row.getBoundingClientRect().top - el.getBoundingClientRect().top - 48
    following.current = el.scrollHeight - el.scrollTop - el.clientHeight < AT_BOTTOM
    setPaused(!following.current)
  }, [])
  return { scroller, paused, onScroll, jump, follow, page, show }
}

// useBrowserOpensItself shows the browser pane when the agent starts a browser step,
// so the person sees the page it works on, as they would beside them. Steps already
// in the log when the session is opened don't, and once the person closes the pane
// it stays closed for this session until they open it again.
//
// The pane is the app's, not a session's, so opening a session whose whole history has
// no browser step closes it: a page from another task beside it says this task has a
// browser it never used. Only once per opening, after the log has caught up.
function useBrowserOpensItself(log: LogState, active: boolean, panes: Panes | undefined, has: boolean, caught: boolean) {
  const seen = useRef<Set<string> | undefined>(undefined)
  const judged = useRef(false)
  const closed = useRef(false)
  const byUs = useRef(false)
  const was = useRef(panes?.browser)
  // Only the person's close keeps it closed: this hook's own leaves a later step free to open it.
  if (was.current && panes && !panes.browser) closed.current = !byUs.current
  if (was.current !== panes?.browser) byUs.current = false
  if (panes?.browser) closed.current = false
  was.current = panes?.browser
  const show = panes?.showBrowser
  const shown = panes?.browser
  useEffect(() => {
    const steps = log.rows.filter((r) => isKind(r.item, 'tool_call') && r.item.tool.startsWith('browser_')).map((r) => r.item.id)
    if (!seen.current) {
      seen.current = new Set(steps)
      return
    }
    const fresh = steps.filter((id) => !seen.current!.has(id))
    for (const id of fresh) seen.current.add(id)
    if (fresh.length > 0 && active && has && show && !shown && !closed.current) show(true)
  }, [log, active, has, show, shown])
  useEffect(() => {
    if (!active) {
      judged.current = false
      return
    }
    if (judged.current || !caught) return
    judged.current = true
    const used = log.rows.some((r) => isKind(r.item, 'tool_call') && r.item.tool.startsWith('browser_'))
    if (!used && log.windowStart === 0 && shown && show) {
      byUs.current = true
      show(false)
    }
  }, [log, active, caught, show, shown])
}
