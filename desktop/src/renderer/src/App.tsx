import { useCallback, useEffect, useMemo, useState } from 'react'
import { type Scenario, scenarios } from '../../fixtures'
import { firstRuns, projects, roster } from '../../fixtures/app'
import { agentFixtures, fixtureModels, fixtureSessionModels, fixtureSetup } from '../../fixtures/settings'
import { Connection, connectionStates } from './Connection'
import { browserFixtures, fixtureBrowser } from '../../fixtures/browser'
import { documentFixtures, fixtureDocument } from '../../fixtures/document'
import { Gallery } from './Gallery'
import { Home } from './Home'
import { Icon } from './Icon'
import { Live } from './Live'
import { NewSession } from './NewSession'
import { Schedules } from './Schedules'
import { demoSchedules, fixtureSchedules } from '../../fixtures/schedules'
import { Palette, Shortcuts } from './Palette'
import { SessionFrame } from './SessionFrame'
import { type SectionId, Settings } from './Settings'
import { Sidebar } from './Sidebar'
import { useAppKeys } from './useAppKeys'
import { useScenarioLog } from './useScenarioLog'
import { type Panes, type Theme, type ThemeChoice, usePanes, useTheme } from './useView'

// A fixture picked from the address, so a screenshot can go straight to a state.
const preview = new URLSearchParams(location.hash.slice(1))
const nothing = () => {}

export function App() {
  const [gallery, setGallery] = useState(() => location.hash === '#gallery')
  const { theme, choice, choose, toggle } = useTheme((preview.get('theme') as Theme | null) ?? undefined)

  const themeButton = (
    <button className="icon-btn" aria-label={theme === 'dark' ? 'Use the light theme' : 'Use the dark theme'} title={theme === 'dark' ? 'Light theme' : 'Dark theme'} onClick={toggle}>
      <Icon name={theme === 'dark' ? 'sun' : 'moon'} size={15} />
    </button>
  )
  const openGallery = useCallback(() => setGallery(true), [])

  if (gallery) return <Gallery onClose={() => setGallery(false)} footer={themeButton} />
  // In Electron the app talks to the daemon. In a browser it has only fixtures.
  if (window.omni?.daemon) return <Live footer={themeButton} onGallery={openGallery} theme={choice} onTheme={choose} />
  return <Fixtures footer={themeButton} onGallery={openGallery} theme={choice} onTheme={choose} />
}

type Sheet = 'palette' | 'new' | 'shortcuts' | 'settings'

function Fixtures({ footer, onGallery, theme, onTheme }: { footer: React.ReactNode; onGallery: () => void; theme: ThemeChoice; onTheme: (next: ThemeChoice) => void }) {
  const [selected, setSelected] = useState<Scenario | undefined>(() => {
    if (preview.get('state')) return undefined
    return scenarios.find((s) => s.id === (preview.get('session') ?? 'approval'))
  })
  // gateways was this section's name before API providers took it in.
  const section = (preview.get('settings') === 'gateways' ? 'providers' : preview.get('settings')) as SectionId | null
  const [sheet, setSheet] = useState<Sheet | undefined>(section ? 'settings' : (preview.get('sheet') as Sheet | undefined))
  const [draft, setDraft] = useState<string>()
  const setup = useMemo(() => fixtureSetup(preview.get('agents') ?? undefined, preview.get('models') ?? undefined, preview.get('mcp') ?? undefined, preview.get('gateways') ?? undefined, preview.get('test') ?? '', preview.get('keys') ?? undefined), [])
  const panes = usePanes()
  const state = preview.get('state')
  const connection = connectionStates.find((c) => c.id === state)
  const first = state?.startsWith('first-run')
  const list = first ? [] : roster

  const keys = useMemo(
    () => ({
      palette: () => setSheet('palette'),
      newSession: () => setSheet('new'),
      inspector: panes.toggleRail,
      sidebar: panes.toggleSidebar,
      shortcuts: () => setSheet('shortcuts'),
      settings: () => setSheet('settings'),
      needs: nothing,
    }),
    [panes.toggleRail, panes.toggleSidebar],
  )
  useAppKeys(keys)
  const [at, setAt] = useState(section ?? undefined)
  const close = useCallback(() => {
    setSheet(undefined)
    setAt(undefined)
    setDraft(undefined)
  }, [])
  const startFrom = (prompt: string) => {
    setDraft(prompt)
    setSheet('new')
  }
  const openModels = () => {
    setAt('providers')
    setSheet('settings')
  }
  const open = (id: string) => setSelected(scenarios.find((s) => s.id === id))
  const commands = [
    { id: 'new', label: 'New session', keys: '⌘N', run: keys.newSession },
    { id: 'inspector', label: 'Show or hide details', keys: '⌘\\', run: keys.inspector },
    { id: 'sidebar', label: 'Show or hide the sidebar', keys: '⌘B', run: keys.sidebar },
    { id: 'settings', label: 'Settings', keys: '⌘,', run: keys.settings },
    { id: 'shortcuts', label: 'Keyboard shortcuts', keys: '?', run: keys.shortcuts },
    { id: 'gallery', label: 'Open the state gallery', run: onGallery },
  ]

  return (
    <div className="app">
      {panes.sidebar && (
        <Sidebar
          items={list}
          selected={selected?.id}
          onSelect={open}
          onNew={keys.newSession}
          onSearch={keys.palette}
          onHide={panes.toggleSidebar}
          over={panes.sidebarOver}
          connected={!connection}
          footer={footer}
          onSettings={keys.settings}
        />
      )}
      {connection && (
        <main className="home">
          <Connection state={connection} onAction={nothing} onShowLog={async () => undefined} />
        </main>
      )}
      {preview.get('screen') === 'schedules' && <Schedules api={undefined} onOpen={nothing} panes={panes} start={fixtureSchedules(preview.get('state') ?? undefined)} />}
      {!connection && !selected && preview.get('screen') !== 'schedules' && (
        <Home items={list} onOpen={open} onNew={keys.newSession} onExample={startFrom} panes={panes} status={first ? firstRuns[state as string] : undefined} setup={setup} onModels={openModels} schedules={preview.get('schedules') === 'off' ? demoSchedules : undefined} onSchedules={nothing} />
      )}
      {/* A session's scroll, draft and expanded rows belong to it, so each gets its own tree. */}
      {selected && <Session key={selected.id} scenario={selected} panes={panes} />}
      {sheet === 'palette' && <Palette sessions={list} commands={commands} onOpen={open} onClose={close} preview={!!preview.get('sheet')} />}
      {sheet === 'shortcuts' && <Shortcuts onClose={close} />}
      {sheet === 'settings' && <Settings api={setup} theme={theme} onTheme={onTheme} onClose={close} start={at} preview={!!section} project={selected?.session.projectId ?? undefined} onNewSession={() => setSheet('new')} />}
      {sheet === 'new' && (
        <NewSession
          api={{ projects, pickFolder: async () => undefined, resolve: async () => null, create: async () => {}, ...(first ? { projects: [] } : {}), status: first ? firstRuns[state as string] : undefined, ...fixtureModels(agentFixtures[preview.get('agents') ?? ''] ?? []) }}
          onConnect={openModels}
          onClose={close}
          start={preview.get('agent') ? { agent: preview.get('agent') as string } : preview.get('path') ? { path: preview.get('path') as string } : draft === undefined ? undefined : { prompt: draft }}
          preview={!!preview.get('sheet')}
        />
      )}
    </div>
  )
}

// A browser state from the address, such as #browser=agent-step, opens the pane on it.
const browserShown = browserFixtures.find((b) => b.id === preview.get('browser'))
// Likewise a document state, such as #document=changed.
const documentShown = documentFixtures.find((d) => d.id === preview.get('document'))

function Session({ scenario: fixture, panes }: { scenario: Scenario; panes: Panes }) {
  const { scenario, log, actions } = useScenarioLog(fixture)
  const browser = useMemo(() => fixtureBrowser(browserShown ?? browserFixtures.find((b) => b.id === 'browsing')!), [])
  const document = useMemo(() => fixtureDocument(documentShown ?? documentFixtures[0]!), [])
  // #menu=few or #menu=many gives the session models to switch to, so its menu can open.
  const models = useMemo(() => fixtureSessionModels(preview.get('menu'), fixture.session), [fixture])
  const { showBrowser, showDocument } = panes
  useEffect(() => {
    if (browserShown) showBrowser(true)
    else if (documentShown) showDocument(true)
  }, [showBrowser, showDocument])
  return <SessionFrame model={scenario} log={log} actions={{ ...actions, browser, document, models }} inspector={panes.rail} offline={scenario.offline || browserShown?.offline || documentShown?.offline} openFile={scenario.openFile} panes={panes} status={scenario.status} />
}
