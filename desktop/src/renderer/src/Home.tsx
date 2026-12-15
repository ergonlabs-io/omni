import type { ReactNode } from 'react'
import { relative, sessionLabel, stateOf, type Schedule, type StatusResult } from '@ergonlabs/omni-client'
import { FAILED, Icon, StateMark } from './Icon'
import { EXAMPLES } from './examples'
import { costWords, todaySpend } from './money'
import { setupProblem } from './readiness'
import { folderName, whenWords } from './scheduleModel'
import { sentence } from './sentence'
import type { SetupApi } from './Settings'
import { AgentCards, useAgents } from './ui'
import { SetupNote } from './Setup'
import { needsYou, type SessionListItem } from './Sidebar'
import type { Panes } from './useView'

type Props = {
  items: SessionListItem[]
  onOpen: (id: string) => void
  onNew: () => void
  onExample?: (prompt: string) => void // opens New session with the prompt filled in, and sends nothing
  panes?: Panes
  status?: StatusResult // undefined until the daemon answers, or if it's too old to
  setup?: SetupApi // what the agent cards act on
  onModels?: () => void // opens Settings on Models & accounts
  schedules?: Schedule[] // the ones that are off and wait for the person, which Home lists under Needs you
  onSchedules?: () => void // opens the Schedules page
}

const RECENT = 6

// Home shows when no session is open (§4.2 of docs/design.md).
export function Home({ items, onOpen, onNew, onExample, panes, status, setup, onModels, schedules = [], onSchedules }: Props) {
  const needs = items.filter(needsYou)
  const running = items.filter((s) => !needsYou(s) && s.session.state === 'running')
  const recent = items.filter((s) => !needsYou(s) && s.session.state !== 'running').slice(0, RECENT)
  const off = schedules.filter(turnedOff)
  const empty = items.length === 0 && off.length === 0
  const problem = status && setupProblem(status)
  const today = costWords(todaySpend(items.map((s) => s.session)))

  return (
    <main className="home">
      {panes && !panes.sidebar && (
        <header className="bar no-side">
          <button className="icon-btn" aria-label="Show the sidebar" title="Show the sidebar  ⌘B" onClick={panes.toggleSidebar}>
            <Icon name="panelLeft" />
          </button>
        </header>
      )}
      <div className="home-scroll">
        {empty ? (
          <div className="home-col start">
            <div className="home-head">
              <h1>No sessions yet</h1>
              {problem && <NewButton onNew={onNew} primary />}
            </div>
            <p className="lede">omni works on the files in a folder of yours: spreadsheets, PDFs, Word documents and slides. Say what you want done in plain words. It keeps going if you close this window, and it asks you before anything risky.</p>
            {/* Said before the first session. The 1.0 app is signed ad hoc, so src/main/updater.ts
                keeps updates off and it makes no network call of its own. A Developer ID build
                checks GitHub: say so here when one ships. */}
            <p className="home-keys">This version of omni doesn’t check for updates: you update it by hand, and Check for Updates… in the omni menu says why. The app makes no network calls of its own: requests to the AI model, and downloads you agree to, go from omni’s background service.</p>
            {status && problem && <Setup status={status} setup={setup} onModels={onModels} />}
            {!problem && (
              <button className="btn primary big" onClick={onNew}>
                <Icon name="plus" size={15} />
                New session
              </button>
            )}
            {!problem && (
              <p className="home-keys">
                {status?.model.default && `New sessions use ${status.model.default}. `}You’ll pick a folder next. <kbd>⌘N</kbd> starts one from anywhere, and <kbd>⌘K</kbd> finds one.
              </p>
            )}
            {onExample && <Examples onExample={onExample} />}
          </div>
        ) : (
          <div className="home-col">
            <div className="home-head">
              <h1>{headline(needs.length, off.length, running.length)}</h1>
              <NewButton onNew={onNew} />
            </div>
            {today && <p className="home-cost">Today’s sessions cost {today} so far, at the model’s list price.</p>}
            {problem && <SetupNote problem={problem} />}
            <List title="Needs you" items={needs} onOpen={onOpen} schedules={off} onSchedules={onSchedules} />
            <List title="Running" items={running} onOpen={onOpen} />
            <List title="Recent" items={recent} onOpen={onOpen} />
          </div>
        )}
      </div>
    </main>
  )
}

// A schedule that is off waits for the person: it never starts again by itself.
const turnedOff = (s: Schedule) => s.state === 'held'

const plural = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`

// The page's heading says everything that waits on the person, so it is never quiet
// while a session or a schedule does.
function headline(sessions: number, schedules: number, running: number) {
  if (sessions + schedules > 0) {
    const parts = [sessions > 0 && plural(sessions, 'session', 'sessions'), schedules > 0 && plural(schedules, 'schedule', 'schedules')].filter(Boolean)
    return `${parts.join(' and ')} ${sessions + schedules === 1 ? 'needs' : 'need'} you`
  }
  return running > 0 ? `${running} running` : 'All quiet'
}

// At the top of the page, so a long checklist can't push it out of a first window.
function NewButton({ onNew, primary }: { onNew: () => void; primary?: boolean }) {
  return (
    <button className={primary ? 'btn primary' : 'btn'} onClick={onNew}>
      <Icon name="plus" size={15} />
      New session
    </button>
  )
}

// Starting points for a first task. A click fills in New session, where the person picks
// the folder, can change the words, and sends it with Create.
export function Examples({ onExample }: { onExample: (prompt: string) => void }) {
  return (
    <section className="home-list home-examples" aria-label="Examples to start from">
      <h2>Or start from an example</h2>
      <div className="home-box">
        {EXAMPLES.map((e) => (
          <button key={e.title} className="home-row home-example" title={e.prompt} onClick={() => onExample(e.prompt)}>
            <span className="home-name">{e.title}</span>
          </button>
        ))}
      </div>
      <p className="home-keys">You’ll pick the folder and can change the words before anything starts.</p>
    </section>
  )
}

function List({ title, items, onOpen, schedules = [], onSchedules }: { title: string; items: SessionListItem[]; onOpen: (id: string) => void; schedules?: Schedule[]; onSchedules?: () => void }) {
  if (items.length === 0 && schedules.length === 0) return null
  return (
    <section className="home-list">
      <h2>{title}</h2>
      <div className="home-box">
        {schedules.map((s) => (
          <button key={s.id} className="home-row" onClick={onSchedules}>
            <Icon name="clock" size={14} />
            <span className="home-name">{s.prompt}</span>
            <span className="home-project">{s.folder ? folderName(s.folder) : whenWords(s)}</span>
            <span className="home-when">Turned off. Turn it on to approve it again</span>
          </button>
        ))}
        {items.map((s) => {
          const state = s.failed ? FAILED : stateOf(s.session)
          return (
            <button key={s.id} className="home-row" onClick={() => onOpen(s.id)}>
              <StateMark state={state} />
              <span className="home-name">{sessionLabel(s.session)}</span>
              <span className="home-project">{s.project}</span>
              <span className="home-when">{state.tone === 'needs' || state.tone === 'danger' ? state.word : relative(s.session.lastActivityAtMs)}</span>
            </button>
          )
        })}
      </div>
    </section>
  )
}

function Setup({ status, setup, onModels }: { status: StatusResult; setup?: SetupApi; onModels?: () => void }) {
  const problem = setupProblem(status)
  const modelBad = problem?.scope === 'model'
  const sandboxBad = status.sandbox.state !== 'available'
  let step = 1
  return (
    <ol className="setup-steps">
      <Step done mark={step++} title="omni is running" />
      <Step done={!modelBad} mark={step++} title={modelBad ? problem.title : `Using ${status.model.default}`}>
        {modelBad && <p>{sentence(problem.body)}</p>}
        {modelBad && onModels && (
          <button className="btn small setup-more" onClick={onModels}>
            Connect a model
          </button>
        )}
        {modelBad && setup && <FirstRunAgents setup={setup} />}
      </Step>
      {sandboxBad && (
        <Step mark={step++} title="This machine can’t confine a session">
          <p>{sentence(status.sandbox.detail ?? '')}</p>
        </Step>
      )}
      <Step mark={step++} title="Start a session in a folder">
        <p>Pick a folder of yours and say what it should do. You can also name a model there.</p>
      </Step>
    </ol>
  )
}

function Step({ done, mark, title, children }: { done?: boolean; mark: number; title: string; children?: ReactNode }) {
  return (
    <li className={done ? 'done' : undefined}>
      <span className="setup-mark">{done ? <Icon name="check" size={13} /> : mark}</span>
      <div className="setup-step">
        <strong>{title}</strong>
        {children}
      </div>
    </li>
  )
}

function FirstRunAgents({ setup }: { setup: SetupApi }) {
  const { value, reload, busy } = useAgents(setup)
  return (
    <div className="setup-agents">
      <p>Already use Claude Code or Codex? Link them here, then start one from New session.</p>
      <AgentCards api={setup} agents={value} onChange={reload} checking={busy} />
    </div>
  )
}
