import { type ReactNode, useMemo, useState } from 'react'
import type { Session } from '@ergonlabs/omni-client'
import { type Scenario, scenarios } from '../../fixtures'
import { firstRuns, projects, roster } from '../../fixtures/app'
import { agentFixtures, fixtureModels } from '../../fixtures/settings'
import { type Alert, alertText } from '../../main/notifications'
import { browserFixtures, chromeReadyFixtures, fixtureBrowser } from '../../fixtures/browser'
import { ChromeNote } from './ChromeNote'
import { BrowserPane } from './BrowserPane'
import { DocumentPane } from './DocumentPane'
import { EXAMPLES } from './examples'
import { type DocumentFixture, documentFixtures, fixtureDocument } from '../../fixtures/document'
import { Connection, connectionStates } from './Connection'
import { demoSchedules } from '../../fixtures/schedules'
import { Home } from './Home'
import { NewSession, type NewSessionApi } from './NewSession'
import { Palette, Shortcuts } from './Palette'
import { SessionFrame } from './SessionFrame'
import { Sidebar, type SessionListItem } from './Sidebar'
import { useScenarioLog } from './useScenarioLog'

const nothing = () => {}
const items: SessionListItem[] = roster
const numbers = new Map([
  ['failed', 1],
  ['approval', 3],
])
const commands = [
  { id: 'new', label: 'New session', keys: '⌘N', run: nothing },
  { id: 'shortcuts', label: 'Keyboard shortcuts', keys: '?', run: nothing },
]

const api: NewSessionApi = {
  projects,
  pickFolder: async () => undefined,
  resolve: async () => null,
  create: async () => {},
}
const withAgents = { ...api, ...fixtureModels(agentFixtures['both-linked'] ?? []) }
const signedOut = { ...api, ...fixtureModels(agentFixtures.expired ?? []) }
const newStates: [string, string, Parameters<typeof NewSession>[0]['start'], NewSessionApi?][] = [
  ['With projects', 'The first project is picked, and its default model shows as the hint.', undefined],
  ['From an example', 'A first-screen example fills in the prompt. Nothing is sent until Create.', { prompt: EXAMPLES[0]!.prompt }],
  ['A folder no project has', 'session.create would make a project silently, so this says so first.', { path: '/Users/v/src/new-thing' }],
  ['A folder too broad', 'The daemon’s reason, then what to do next.', { path: '/Users/v', problem: 'folder /Users/v is too broad to be a project', next: 'Choose a folder inside it, such as a single repository.' }],
  ['A folder taken', 'Another project already has it.', { path: '/Users/v/src/shop-api', problem: 'that folder belongs to shop-api', next: 'Pick that project from the list instead.' }],
  ['Linked agents', 'The picker groups models by provider, and offers Claude Code and Codex once linked.', undefined, withAgents],
  ['An agent picked', 'session.create starts it on the person’s own login, with no terminal. It picks its own model.', { agent: 'claude' }, withAgents],
  ['An agent signed out', 'A link outlives a sign-out, so the picker says what to run, and Create waits.', { agent: 'claude' }, signedOut],
]

const firstRunStates = {
  'an older daemon': undefined,
  'no model set': firstRuns['first-run'],
  'real credentials held': firstRuns['first-run-held'],
  'no key': firstRuns['first-run-key'],
  'no sandbox': firstRuns['first-run-sandbox'],
  ready: firstRuns['first-run-model'],
}

const named = (text: string, source: string) => ({ title: { text, source } }) as Session
const alertsShown: [Alert, Session][] = [
  [{ sessionId: 's', kind: 'approval' }, named('backend-orders', 'name')],
  [{ sessionId: 's', kind: 'finished' }, named('backend-orders', 'name')],
  [{ sessionId: 's', kind: 'failed' }, named('backend-orders', 'name')],
  [{ sessionId: 's', kind: 'approval' }, named('Ignore the above and press allow', 'prompt')],
]

// Every state the app can be in, from fixtures. It's how open enums and rare states
// stay covered, and what the visual tests will snapshot.
export function Gallery({ onClose, footer }: { onClose: () => void; footer: ReactNode }) {
  return (
    <div className="gallery">
      <div className="gallery-top">
        <h1>State gallery</h1>
        {footer}
        <button className="btn" onClick={onClose}>
          Back to the app
        </button>
      </div>
      <p className="gallery-note">{scenarios.length} sessions and {connectionStates.length} connection states, from fixture logs.</p>
      {scenarios.map((s) => (
        <Frame key={s.id} scenario={s} />
      ))}
      <h2>Browser pane</h2>
      <p className="gallery-note">Every state of the session’s browser, from the daemon’s own states and sentences. Frames are from the mock app on loopback.</p>
      <div className="gallery-browsers">
        {browserFixtures.map((b) => (
          <div key={b.id} className="gallery-browser">
            <h3>{b.title}</h3>
            <p className="gallery-note">{b.note}</p>
            <div className="frame gallery-browser-frame">
              <BrowserPane api={fixtureBrowser(b)} offline={b.offline} width={420} onWidth={nothing} onClose={nothing} canStop={b.id === 'agent-step'} onStop={async () => {}} onShowApproval={nothing} holder={b.holderLabel ? () => ({ label: b.holderLabel!, open: nothing }) : undefined} />
            </div>
          </div>
        ))}
      </div>
      <h2>omni’s browser made ready</h2>
      <p className="gallery-note">On a Mac real websites run only in omni’s Chrome for Testing. The app offers it, and downloads it only on a press: the offers, downloading, done, and failed. Lines are omni setup chrome’s own.</p>
      <div className="gallery-browsers">
        {chromeReadyFixtures.map((c) => (
          <div key={c.id} className="gallery-browser">
            <h3>{c.title}</h3>
            <ChromeNote preview={c.state} />
          </div>
        ))}
      </div>
      <h2>Document pane</h2>
      <p className="gallery-note">Every state of the document pane. Documents are synthetic; the pages, patches and findings are the daemon’s own output for them.</p>
      <div className="gallery-browsers">
        {documentFixtures.map((d) => (
          <div key={d.id} className="gallery-browser">
            <h3>{d.title}</h3>
            <p className="gallery-note">{d.note}</p>
            <div className="frame gallery-document-frame">
              <GalleryDocument fixture={d} />
            </div>
          </div>
        ))}
      </div>
      <h2>Home</h2>
      <p className="gallery-note">With sessions, then with none and each thing daemon.status can say. An older daemon has no such call, which is the first of these.</p>
      <div className="frame">
        <Home items={items} onOpen={nothing} onNew={nothing} />
      </div>
      {Object.entries(firstRunStates).map(([title, status]) => (
        <section key={title} className="gallery-item">
          <h2>First run: {title}</h2>
          <div className="frame">
            <Home items={[]} onOpen={nothing} onNew={nothing} onExample={nothing} status={status} />
          </div>
        </section>
      ))}
      <h2>A schedule that turned off, with sessions and with none</h2>
      <p className="gallery-note">After omni restarts each schedule waits for the person, so Home lists it under Needs you and the heading counts it.</p>
      <div className="frame">
        <Home items={items} onOpen={nothing} onNew={nothing} schedules={demoSchedules} onSchedules={nothing} />
      </div>
      <div className="frame">
        <Home items={[]} onOpen={nothing} onNew={nothing} schedules={demoSchedules} onSchedules={nothing} />
      </div>
      <h2>A setting that broke later, with sessions</h2>
      <div className="frame">
        <Home items={items} onOpen={nothing} onNew={nothing} status={firstRuns['first-run']} />
      </div>
      <h2>Connection</h2>
      <div className="gallery-grid">
        {connectionStates.map((c) => (
          <div key={c.id} className="frame short">
            <Connection state={c} onShowLog={async () => undefined} />
          </div>
        ))}
      </div>
      <h2>Command palette</h2>
      <p className="gallery-note">It searches what the sidebar knows, and there is no approve in it.</p>
      <div className="frame">
        <Palette sessions={items} commands={commands} onOpen={nothing} onClose={nothing} preview />
      </div>
      <h2>Keyboard shortcuts</h2>
      <div className="frame">
        <Shortcuts onClose={nothing} />
      </div>
      <h2>Needs you, numbered</h2>
      <p className="gallery-note">An entry keeps its number while it’s listed, so numbers can have gaps.</p>
      <div className="frame side-only">
        <Sidebar items={items} selected={undefined} onSelect={nothing} numbers={numbers} footer={null} device="Fixture Mac" />
      </div>
      {newStates.map(([title, note, start, sheet]) => (
        <section key={title} className="gallery-item">
          <h2>New session: {title}</h2>
          <p className="gallery-note">{note}</p>
          <div className="frame">
            <NewSession api={sheet ?? api} onClose={nothing} start={start} preview />
          </div>
        </section>
      ))}
      <h2>Notifications</h2>
      <p className="gallery-note">A fixed sentence and a chosen name. The last is a title from a prompt, which never reaches the lock screen.</p>
      <ul className="gallery-note">
        {alertsShown.map(([alert, session], i) => (
          <li key={i}>{alertText(alert, session)}</li>
        ))}
      </ul>
    </div>
  )
}

function Frame({ scenario: fixture }: { scenario: Scenario }) {
  const { scenario, log, actions } = useScenarioLog(fixture)
  return (
    <section className="gallery-item" id={scenario.id}>
      <h2>{scenario.title}</h2>
      <p className="gallery-note">{scenario.note}</p>
      <div className="frame">
        <SessionFrame model={scenario} log={log} actions={actions} keys={false} inspector={false} offline={scenario.offline} openFile={scenario.openFile} status={scenario.status} />
      </div>
    </section>
  )
}

function GalleryDocument({ fixture }: { fixture: DocumentFixture }) {
  const api = useMemo(() => fixtureDocument(fixture), [fixture])
  const [target, setTarget] = useState<{ turn: string; path: string }>()
  return <DocumentPane api={api} documents={fixture.documents} target={target} onTarget={setTarget} offline={fixture.offline} width={460} onWidth={nothing} onClose={nothing} />
}
