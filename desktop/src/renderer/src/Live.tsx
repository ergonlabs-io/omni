import { toOutcome } from './stopOutcome'
import { decideAs } from './personYes'
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import {
  artifactPart,
  follow,
  type Following,
  followRoster,
  initial,
  type LogState,
  newMsgId,
  type OmniClient,
  type Part,
  type Project,
  RpcError,
  type Roster,
  sessionLabel,
  type StatusResult,
  turnFailed,
  uploadArtifact,
} from '@ergonlabs/omni-client'
import { Connection, type ConnectionState } from './Connection'
import { behind, FAR, loadsBack, type Target } from './found'
import { RestartWait } from './DaemonVersions'
import { DiskImageNote } from './DiskImageNote'
import { ChromeNote } from './ChromeNote'
import { type Connected, keepConnected } from './daemon'
import { Home, turnedOff } from './Home'
import { keepWarm, numberNeeds } from './lists'
import type { McpApi } from './McpSignIn'
import type { ModelApi } from './ModelMenu'
import { NewSession, type NewSessionApi } from './NewSession'
import { type Command, Palette, searchOf, Shortcuts } from './Palette'
import { browserApi } from './browserApi'
import { documentApi } from './documentApi'
import { putBackApi } from './putBackApi'
import { SessionFrame } from './SessionFrame'
import { type ScheduleApi, Schedules } from './Schedules'
import { useLoaded } from './ui'
import type { Actions } from './SessionView'
import type { OtherSession } from './browser'
import type { KeyFixApi } from './KeyFix'
import { passwordApi } from './passwordApi'
import type { Focus } from './Providers'
import { type SectionId, Settings, type SetupApi } from './Settings'
import { needsYou, Sidebar, type SessionListItem } from './Sidebar'
import { treeSpend } from './money'
import { enableIn } from './keys'
import { useReadiness } from './readiness'
import type { ReadCapture } from './consequence'
import { useAppKeys } from './useAppKeys'
import { useSenders } from './useSenders'
import { type Panes, type ThemeChoice, usePanes } from './useView'

const WINDOW = 2000 // entries a view loads, so a long session opens fast
const EMPTY: Roster = { sessions: new Map(), approvals: new Map(), escalations: new Map() }
type Sheet = 'palette' | 'new' | 'shortcuts' | 'settings'

export function Live({ footer, onGallery, theme, onTheme }: { footer: ReactNode; onGallery: () => void; theme: ThemeChoice; onTheme: (next: ThemeChoice) => void }) {
  const bridge = window.omni?.daemon
  const [client, setClient] = useState<OmniClient>()
  const [trouble, setTrouble] = useState<ConnectionState>()
  const [roster, setRoster] = useState<Roster>(EMPTY)
  const [projects, setProjects] = useState<Project[]>([])
  const [selected, setSelected] = useState<string>()
  const [target, setTarget] = useState<Target & { id: string }>() // where a search opened a session
  const [warm, setWarm] = useState<string[]>([])
  const [sheet, setSheet] = useState<Sheet>()
  const [scheduling, setScheduling] = useState(false) // the schedules screen, over whichever session is open
  const [draft, setDraft] = useState<string>() // an example's prompt, for New session to open with
  const [focus, setFocus] = useState<Focus>() // a session's missing key, which Settings opens on
  const [section, setSection] = useState<SectionId>() // where the next Settings opens
  const panes = usePanes()
  const status = useReadiness(client)
  const numbers = useRef<ReadonlyMap<string, number>>(new Map())
  const connection = useRef<Connected>(undefined)

  const open = useCallback((id: string, at?: Target) => {
    setScheduling(false)
    setSelected(id)
    setWarm((w) => keepWarm(w, id))
    setTarget(at && { ...at, id })
  }, [])

  useEffect(() => {
    window.omni?.setOpenSession(selected)
  }, [selected])

  // A click on a notification, whether the window was already here or not.
  useEffect(() => {
    window.omni?.onOpenSession(open)
    void window.omni?.takeOpenSession().then((id) => {
      if (id) open(id)
    })
  }, [open])

  useEffect(() => {
    if (!bridge) return
    const connected = keepConnected(bridge, (c, t) => {
      setClient(c)
      setTrouble(t)
    })
    connection.current = connected
    return connected.stop
  }, [bridge])

  useEffect(() => {
    if (!client) return
    let feed: { stop: () => void } | undefined
    let stopped = false
    const projectsLoaded = client.call('project.list', {}).then((p) => setProjects(p.projects ?? []))
    void projectsLoaded.catch(() => {})
    void followRoster(client, setRoster).then(
      (f) => {
        if (stopped) f.stop()
        else feed = f
      },
      () => {}, // a closed connection, which keepConnected is already handling
    )
    return () => {
      stopped = true
      feed?.stop()
    }
  }, [client])

  const setup = useMemo<SetupApi | undefined>(
    () =>
      client && {
        agents: async () => (await client.call('agent.status', {})).agents ?? [],
        link: async (agent, linked) => void (await client.call('agent.link', { agent, linked })),
        models: () => client.call('model.list', {}),
        refreshModels: (provider) => client.call('model.refresh', { provider }),
        setModel: async (model, backend) => void (await client.call('daemon.setModel', { model, backend })),
        status: () => client.call('daemon.status', {}),
        settings: () => client.call('daemon.settings', {}),
        mcp: {
          list: async () => (await client.call('mcpAuth.list', {})).bindings ?? [],
          begin: (url) => client.call('mcpAuth.begin', { url }),
          open: (signIn) => client.call('mcpAuth.open', { signIn }),
          progress: (signIn) => client.call('mcpAuth.status', { signIn }),
          cancel: async (signIn) => void (await client.call('mcpAuth.cancel', { signIn })),
          signOut: async (url) => void (await client.call('mcpAuth.signOut', { url })),
          browse: async (url) => window.omni?.openExternal(url),
        },
        gateways: {
          list: () => client.call('gateway.list', {}),
          save: (p) => client.call('gateway.save', p),
          // The key goes to the main process, as a provider's does: never on this connection.
          setKey: async (name, key) => {
            if (!window.omni?.gateways) throw new Error('This app can only set a key in its own window.')
            const answer = await window.omni.gateways.setKey({ name, key })
            if (!answer.ok) throw new Error(answer.problem)
          },
          test: (name, model) => client.call('gateway.test', { name, model }),
          refresh: (name) => client.call('gateway.refresh', { name }),
          remove: async (name) => void (await client.call('gateway.remove', { name })),
          select: async (name, model) => void (await client.call('gateway.select', { name, model })),
        },
        // add is the main process's: the key never goes on this connection.
        keys: {
          list: () => client.call('key.list', {}),
          add: async (input) => (window.omni?.keys ? window.omni.keys.add(input) : { ok: false, problem: 'This app can only add a key in its own window.' }),
          scope: (p) => client.call('key.scope', p),
          remove: (provider) => client.call('key.remove', { provider }),
          setDayCap: (dayMaxDollars) => client.call('budget.setDayCap', { dayMaxDollars }),
          projects: async () => (await client.call('project.list', {})).projects ?? [],
        },
        projectConfig: {
          projects: async () => (await client.call('project.list', {})).projects ?? [],
          get: (ref) => client.call('project.config.get', ref),
          history: async (ref) => (await client.call('project.config.history', ref)).changes ?? [],
          set: (ref, key, value, ifRev, confirm) => client.call('project.config.set', { ...ref, key, value, ifRev, confirm }),
          unset: (ref, key, ifRev, confirm) => client.call('project.config.unset', { ...ref, key, ifRev, confirm }),
          replace: (ref, settings, ifRev, confirm) => client.call('project.config.replace', { ...ref, settings, ifRev, confirm }),
        },
      },
    [client],
  )

  const search = useMemo(() => client && searchOf((params) => client.call('session.search', params)), [client])

  const schedules = useMemo<ScheduleApi | undefined>(
    () =>
      client && {
        list: () => client.call('schedule.list', {}),
        create: (params) => client.call('schedule.create', params),
        update: (scheduleId, action, by) => client.call('schedule.update', { scheduleId, action, by }),
        remove: (scheduleId) => client.call('schedule.delete', { scheduleId }),
        pickFolder: async () => window.omni?.pickFolder(),
      },
    [client],
  )

  // Schedules that are off wait for the person, so Home lists them. Read on the same beat
  // as the Schedules page, and only for a daemon that keeps schedules.
  const keepsSchedules = !!client?.hello.capabilities?.includes('schedules')
  const scheduleList = useLoaded(keepsSchedules ? schedules?.list : undefined)
  const reloadSchedules = scheduleList.reload
  useEffect(() => {
    if (!keepsSchedules) return
    const timer = setInterval(reloadSchedules, 4000)
    return () => clearInterval(timer)
  }, [keepsSchedules, reloadSchedules])

  // A session can bring a project this app hasn't seen.
  const unknownProject = useMemo(
    () => [...roster.sessions.values()].some((s) => s.projectId && !projects.some((p) => p.id === s.projectId)),
    [roster, projects],
  )
  useEffect(() => {
    if (unknownProject) void client?.call('project.list', {}).then((p) => setProjects(p.projects ?? []), () => {})
  }, [client, unknownProject])

  const items = useMemo<SessionListItem[]>(
    () =>
      [...roster.sessions.values()].sort((a, b) => b.lastActivityAtMs - a.lastActivityAtMs).map((session) => ({
        id: session.id,
        session,
        failed: turnFailed(session),
        project: projects.find((p) => p.id === session.projectId)?.name ?? 'other',
      })),
    [roster, projects],
  )
  const current = items.find((i) => i.id === selected)
  // otherSession names the session holding a project's browser by its title, never
  // its ID, with a way to go to it and stop it there.
  const otherSession = useCallback(
    (id: string): OtherSession | undefined => {
      const s = roster.sessions.get(id)
      return s && { label: sessionLabel(s), open: () => open(id) }
    },
    [roster, open],
  )
  const names = useMemo(() => [...roster.sessions.values()].map((s) => `${s.id} ${s.address} ${s.name}`).join('\n'), [roster])
  numbers.current = numberNeeds(numbers.current, items.filter(needsYou).map((i) => i.id))

  const keys = useMemo(
    () => ({
      palette: () => setSheet('palette'),
      newSession: () => setSheet('new'),
      inspector: panes.toggleRail,
      sidebar: panes.toggleSidebar,
      shortcuts: () => setSheet('shortcuts'),
      settings: () => setSheet('settings'),
      needs: (n: number) => {
        const hit = [...numbers.current].find(([, at]) => at === n)
        if (hit) open(hit[0])
      },
    }),
    [open, panes.toggleRail, panes.toggleSidebar],
  )
  useAppKeys(keys)
  // The app menu's Settings…, clicked with this window open or to open it.
  useEffect(() => {
    window.omni?.onOpenSettings?.(keys.settings)
    void window.omni?.takeOpenSettings?.().then((wanted) => {
      if (wanted) keys.settings()
    })
  }, [keys])
  const closeSheet = useCallback(() => {
    setSheet(undefined)
    setDraft(undefined)
    setFocus(undefined)
    setSection(undefined)
  }, [])
  // An example fills in New session's prompt. The person still picks a folder and sends it.
  const startFrom = useCallback((prompt: string) => {
    setDraft(prompt)
    setSheet('new')
  }, [])
  const openModels = useCallback(() => {
    setSection('providers')
    setSheet('settings')
  }, [])
  // Keeps the draft, so an example that had no model to run on is still there.
  const startAfterSetup = useCallback(() => {
    setFocus(undefined)
    setSection(undefined)
    setSheet('new')
  }, [])
  // New session had no model to offer: connect one, then come back to the same words.
  const connectFrom = useCallback(
    (prompt: string) => {
      setDraft(prompt || undefined)
      openModels()
    },
    [openModels],
  )
  // A session refused for a missing key opens API providers on that key and project.
  const addKeyFor = useCallback((provider: string, project?: string, gateway?: string) => {
    setFocus({ provider: provider || undefined, project, gateway })
    setSheet('settings')
  }, [])

  const commands: Command[] = [
    { id: 'new', label: 'New session', keys: '⌘N', run: keys.newSession },
    { id: 'inspector', label: 'Show or hide details', keys: '⌘\\', run: keys.inspector },
    { id: 'sidebar', label: 'Show or hide the sidebar', keys: '⌘B', run: keys.sidebar },
    { id: 'schedules', label: 'Schedules', run: () => setScheduling(true) },
    { id: 'settings', label: 'Settings', keys: '⌘,', run: keys.settings },
    { id: 'shortcuts', label: 'Keyboard shortcuts', keys: '?', run: keys.shortcuts },
    // A developer's tool, full of made-up sessions: only for a copy run from source.
    ...(window.omni?.fromSource ? [{ id: 'gallery', label: 'Open the state gallery', run: onGallery }] : []),
  ]

  const newSession: NewSessionApi = {
    projects,
    status,
    pickFolder: async () => window.omni?.pickFolder(),
    resolve: async (path) => {
      if (!client) throw new Error('Reconnecting, so nothing was sent.')
      return (await client.call('project.resolve', { path })).project
    },
    create: async ({ clientMsgId, projectId, path, model, agent, prompt }) => {
      if (!client) throw new Error('Reconnecting, so nothing was sent.')
      const input = prompt ? { content: [{ type: 'text', text: prompt }] } : undefined
      const { session } = await client.call('session.create', { clientMsgId, projectId, path, model, agent, input })
      open(session.id)
    },
    models: setup?.models,
  }

  // Only what can't work takes the whole window. A session you're in stays readable.
  const blocked = trouble && !client && (!current || trouble.blocks)

  return (
    <div className="app">
      {panes.sidebar && (
        <Sidebar
          items={items}
          selected={scheduling ? undefined : selected}
          onSelect={open}
          onHome={() => {
            setScheduling(false)
            setSelected(undefined)
          }}
          homeOn={!scheduling && !selected}
          onSchedules={() => setScheduling(true)}
          schedulesOn={scheduling}
          schedulesNeed={(scheduleList.value?.schedules ?? []).filter(turnedOff).length}
          onNew={keys.newSession}
          onSearch={keys.palette}
          onHide={panes.toggleSidebar}
          over={panes.sidebarOver}
          numbers={numbers.current}
          device={client?.hello.daemon.device ?? 'Not connected'}
          connected={!!client}
          footer={footer}
          onSettings={keys.settings}
        />
      )}
      {blocked && (
        <main className="home">
          <Connection state={trouble} onAction={() => (trouble.id === 'diskimage' ? void window.omni?.diskImage?.move() : connection.current?.act(trouble))} onShowLog={bridge?.showLog} />
        </main>
      )}
      {!blocked && scheduling && <Schedules api={schedules} unsupported={!!client && !client.hello.capabilities?.includes('schedules')} onOpen={open} panes={panes} />}
      {!blocked && !scheduling && !current && <Home items={items} onOpen={open} onNew={keys.newSession} onExample={startFrom} panes={panes} status={status} setup={setup} onModels={openModels} schedules={scheduleList.value?.schedules ?? undefined} onSchedules={() => setScheduling(true)} />}
      {warm.map((id) => {
        const item = items.find((i) => i.id === id)
        return item && <LiveSession key={id} client={client} item={item} spent={treeSpend(item.session, roster.sessions.values())} active={!blocked && !scheduling && id === selected} inspector={panes.rail} panes={panes} status={status} mcp={setup?.mcp} names={names} onAddKey={addKeyFor} otherSession={otherSession} target={target?.id === id ? target : undefined} />
      })}
      {trouble?.id !== 'diskimage' && <DiskImageNote />}
      {client && <ChromeNote />}
      {client && <RestartWait />}
      {sheet === 'palette' && <Palette sessions={items} commands={commands} onOpen={open} onClose={closeSheet} search={search} />}
      {sheet === 'shortcuts' && <Shortcuts onClose={closeSheet} />}
      {sheet === 'settings' && <Settings api={setup} theme={theme} onTheme={onTheme} onClose={closeSheet} project={current?.session.projectId ?? undefined} focus={focus} start={focus ? 'providers' : section} onNewSession={startAfterSetup} />}
      {sheet === 'new' && <NewSession api={newSession} onClose={closeSheet} onConnect={connectFrom} start={draft === undefined ? undefined : { prompt: draft }} />}
    </div>
  )
}

// A warm session stays mounted behind the open one, with its subscription, scroll and
// draft, so that coming back to it is instant. Past the limit it unmounts, which
// unsubscribes it.
function LiveSession({ client, item, spent, active, inspector, panes, status, mcp, names, onAddKey, otherSession, target }: { target: Target | undefined; otherSession: (id: string) => OtherSession | undefined; client: OmniClient | undefined; item: SessionListItem; spent: number | undefined; active: boolean; inspector: boolean; panes: Panes; status: StatusResult | undefined; mcp: McpApi | undefined; names: string; onAddKey: (provider: string, project?: string, gateway?: string) => void }) {
  const id = item.id
  const [log, setLog] = useState<LogState>(() => initial(item.session))
  const held = useRef<LogState>(undefined) // survives a reconnect, so catch-up starts at the cursor
  const reading = useRef<Promise<Following>>(undefined) // the follow on the current connection, once it has opened
  const [problem, setProblem] = useState<string>()
  const [refused, setRefused] = useState<string>() // what the daemon said to the last action
  const [pausedUntil, setPausedUntil] = useState<number>() // when the daemon asks the person again after a no (asksPaused)
  const senders = useSenders(client, log, names)

  useEffect(() => {
    if (!client) return
    let feed: Following | undefined
    let stopped = false
    const from = held.current ? undefined : Math.max(0, item.session.lastSeq - WINDOW)
    const opening = follow(client, id, {
      from,
      state: held.current,
      onChange: (state) => {
        held.current = state
        setLog(state)
      },
    })
    reading.current = opening
    void opening.then(
      (f) => {
        if (stopped) f.stop()
        else feed = f
      },
      (e: unknown) => setProblem(String(e instanceof Error ? e.message : e)),
    )
    return () => {
      stopped = true
      feed?.stop()
      if (reading.current === opening) reading.current = undefined
    }
    // Only a new connection reopens the view: item changes with every poll.
  }, [client, id])

  // An entry a search found may be further back than the view loads to begin with.
  // One very far back is loaded only once the person asks for it.
  const short = behind(log.windowStart, target)
  const [asked, setAsked] = useState<Target>()
  const load = loadsBack(short, asked === target)
  useEffect(() => {
    // A failure leaves what's loaded, and Load earlier at the top to try again.
    if (load) void reading.current?.then((f) => f.earlier(short + 20)).catch(() => setAsked(undefined))
  }, [load, short, client])
  const far = short > FAR ? { entries: short, loading: asked === target, load: () => setAsked(target) } : undefined

  // A refusal is about a moment. Once the session has moved on, it's about nothing.
  useEffect(() => setRefused(undefined), [item.session.state])

  // Actions are held back while disconnected, never queued.
  const guard = (run: (c: OmniClient) => Promise<unknown>) => async () => {
    setRefused(undefined)
    try {
      if (!client) throw new Error('Reconnecting, so nothing was sent.')
      await run(client)
    } catch (e) {
      setRefused(e instanceof RpcError || e instanceof Error ? e.message : String(e))
      throw e
    }
  }

  const connected = () => {
    if (!client) throw new Error('Reconnecting, so nothing was sent.')
    return client
  }
  const project = item.session.projectId ?? undefined
  const browser = useMemo(() => (client ? browserApi(client, id, project) : undefined), [client, id, project])
  const projectName = item.project
  const keyFix = useMemo<KeyFixApi | undefined>(
    () =>
      client && {
        list: () => client.call('key.list', {}),
        // Enabling adds this project to what the key covers, as key.scope replaces it.
        enable: async (provider) => {
          if (!project) throw new Error('This session has no project to enable a key in.')
          const k = (await client.call('key.list', {})).keys?.find((x) => x.provider === provider)
          if (!k?.added) throw new Error('There’s no key to enable. Add one.')
          if (k.allProjects) return
          await client.call('key.scope', enableIn(k, project))
        },
        add: (provider) => onAddKey(provider, project),
        replace: (where) => onAddKey(where.provider ?? '', project, where.gateway),
        project,
        projectName: projectName === 'other' ? undefined : projectName,
      },
    [client, project, projectName, onAddKey],
  )
  const document = useMemo(() => (client ? documentApi(client, id, window.omni?.openDocument) : undefined), [client, id])
  const passwords = useMemo(() => (client ? passwordApi(client, id, window.omni?.documents) : undefined), [client, id])
  const putBack = useMemo(() => (client ? putBackApi(client, id) : undefined), [client, id])
  // The model menu: one per session and connection, as the menu reads it again when it changes.
  const models = useMemo<ModelApi | undefined>(
    () =>
      client && {
        list: () => client.call('session.models', { sessionId: id }),
        set: async (model, clientMsgId) => (await client.call('session.setModel', { sessionId: id, model, clientMsgId })).session,
      },
    [client, id],
  )
  const readCapture = useMemo<ReadCapture | undefined>(
    () => client && ((sha256, session) => client.call('session.readCapture', { sessionId: session, sha256 })),
    [client],
  )
  const actions: Actions = {
    readCapture,
    otherSession,
    models,
    mcp,
    passwords,
    keyFix,
    browser,
    document,
    putBack,
    earlier: async () => {
      if (!reading.current) throw new Error('Reconnecting, so nothing was read.')
      await (await reading.current).earlier()
    },
    send: (text, clientMsgId, files) => {
      const words: Part[] = text ? [{ type: 'text', text }] : []
      return guard((c) => c.call('session.submit', { sessionId: id, clientMsgId, input: { content: [...words, ...files.map(artifactPart)] } }))()
    },
    attach: {
      limits: async () => (await connected().call('artifact.check', {})).limits,
      upload: (file, onProgress) => uploadArtifact(connected(), file, { sessionId: id, onProgress }),
      discard: async (artifact) => void (await connected().call('artifact.discard', { id: artifact })),
    },
    stop: () => guard((c) => c.call('session.interrupt', { sessionId: id }))(),
    resume: () => guard((c) => c.call('session.resume', { sessionId: id, clientMsgId: newMsgId() }))(),
    retry: () => guard((c) => c.call('session.resume', { sessionId: id, clientMsgId: newMsgId(), retry: true }))(),
    forceStopTurn: async () => {
      setRefused(undefined)
      return toOutcome(await connected().call('session.stop', { sessionId: id, clientMsgId: newMsgId() }))
    },
    forceStop: (pid) => guard((c) => c.call('session.killWriter', { sessionId: id, pid }))(),
    decide: (approvalId, decision, response, message, stop) => {
      setRefused(undefined)
      // Words and a stop go only with a no, the daemon's rule too: approval.decide refuses them on a yes.
      const no = decision.startsWith('reject')
      const said = { ...(message && no ? { message } : {}), ...(stop && no ? { stop: true } : {}) }
      const input = { sessionId: id, approvalId, decision, response, clientMsgId: newMsgId(), ...said }
      void decideAs({ tainted: item.session.tainted, app: window.omni?.approvals, pipe: () => connected().call('approval.decide', input as never), input, onPaused: setPausedUntil }).then(
        (problem) => problem && setRefused(problem),
        (e: unknown) => setRefused(e instanceof Error ? e.message : String(e)),
      )
    },
  }

  return (
    <div className="slot" hidden={!active}>
      <SessionFrame model={{ ...item, problem: refused ?? problem, senders, spent, pausedUntil }} log={log} actions={actions} active={active} inspector={inspector} offline={!client} panes={panes} status={status} target={target} far={far} />
    </div>
  )
}
