import { useEffect, useRef, useState, type ReactNode } from 'react'
import type { AgentStatus, ModelInfo, ModelListResult, SettingsResult, StatusResult } from '@ergonlabs/omni-client'
import { DEFAULT_PREFS, type Level, type Prefs } from '../../main/prefs'
import { useCliPath, withCli } from './cliCommand'
import { Copy } from './Copy'
import { DaemonVersions } from './DaemonVersions'
import type { GatewayApi } from './Gateways'
import { Icon, type IconName } from './Icon'
import { type McpApi, message, SignInAsk, typeset, useSignIn } from './McpSignIn'
import { agentState, groups, heldLine, listLine } from './models'
import { type Focus, Providers } from './Providers'
import type { KeysApi } from './keys'
import { ProjectSettings } from './ProjectSettings'
import type { ProjectConfigApi } from './projectEdit'
import { sentence } from './sentence'
import { AgentCards, Bad, Head, Offline, Segments, Switch, useAgents, useLoaded } from './ui'
import { useDialog } from './useDialog'
import { DEFAULT_VIEW, load, save, type ThemeChoice } from './useView'
import { ReduceMotion, ShareLook, ThemePicker, Toybox, useBundledSkins } from './look/LookSettings'
import { useLook, useScheme } from './look/look'

// Everything here that decides or stores anything is the daemon's, except General and
// Notifications, which are this Mac's. The app draws what comes back and forwards clicks,
// so the CLI can do all of it too (§4.11 of docs/design.md).
export type SetupApi = {
  agents: () => Promise<AgentStatus[]>
  link: (agent: string, linked: boolean) => Promise<void>
  models: () => Promise<ModelListResult>
  // refreshModels asks providers for their models, which model.list never does.
  refreshModels: (provider?: string) => Promise<ModelListResult>
  setModel: (model: string, backend?: string) => Promise<void>
  status: () => Promise<StatusResult>
  settings: () => Promise<SettingsResult>
  mcp: McpApi
  gateways: GatewayApi
  keys: KeysApi
  projectConfig: ProjectConfigApi
}

export type SectionId = 'general' | 'toybox' | 'notifications' | 'models' | 'providers' | 'mcp' | 'sandbox' | 'project'

const SECTIONS: { id: SectionId; label: string; icon: IconName }[] = [
  { id: 'general', label: 'General', icon: 'sliders' },
  { id: 'toybox', label: 'Toybox', icon: 'sliders' },
  { id: 'notifications', label: 'Notifications', icon: 'bell' },
  { id: 'models', label: 'Models & accounts', icon: 'model' },
  { id: 'providers', label: 'API providers', icon: 'globe' },
  { id: 'mcp', label: 'MCP servers', icon: 'plug' },
  { id: 'sandbox', label: 'Sandbox & privacy', icon: 'shield' },
  { id: 'project', label: 'This project', icon: 'project' },
]

type Props = {
  api: SetupApi | undefined // undefined while the connection is down
  theme: ThemeChoice
  onTheme: (next: ThemeChoice) => void
  onClose: () => void
  start?: SectionId
  preview?: boolean
  project?: string // the project of the session that's open, which "this project" means
  focus?: Focus // a session's missing key, which opens API providers on it
  onNewSession?: () => void // closes this and opens New session
}

export function Settings({ api, theme, onTheme, onClose, start = 'general', preview, project, focus, onNewSession }: Props) {
  const [section, setSection] = useState<SectionId>(start)
  const dialog = useRef<HTMLDivElement>(null)
  useDialog(dialog, onClose, preview)

  return (
    <div className="scrim settings-scrim" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div ref={dialog} className="settings" role="dialog" aria-modal="true" aria-label="Settings" tabIndex={-1}>
        <nav className="set-nav" aria-label="Settings sections">
          <h2>Settings</h2>
          {SECTIONS.map((s) => (
            <button key={s.id} className={s.id === section ? 'set-tab on' : 'set-tab'} aria-current={s.id === section ? 'page' : undefined} onClick={() => setSection(s.id)}>
              <Icon name={s.icon} size={15} />
              <span>{s.label}</span>
            </button>
          ))}
        </nav>
        <div className="set-body">
          <button className="icon-btn set-close" aria-label="Close settings" title="Close  Esc" onClick={onClose}>
            <Icon name="x" size={15} />
          </button>
          {section === 'general' && <General theme={theme} onTheme={onTheme} />}
          {section === 'toybox' && <ToyboxSection />}
          {section === 'notifications' && <Notifications />}
          {section === 'models' && <Models api={api} onGateways={() => setSection('providers')} />}
          {section === 'providers' && (api ? <Providers keys={api.keys} gateways={api.gateways} models={api.models} project={project} focus={focus} onStart={onNewSession} /> : <Offline />)}
          {section === 'mcp' && <McpServers api={api} />}
          {section === 'sandbox' && <Sandbox api={api} />}
          {section === 'project' && <ProjectSettings api={api?.projectConfig} project={project} />}
        </div>
      </div>
    </div>
  )
}

function Row({ label, note, children }: { label: string; note?: ReactNode; children: ReactNode }) {
  return (
    <div className="set-row">
      <div className="set-label">
        <span>{label}</span>
        {note && <p>{note}</p>}
      </div>
      <div className="set-control">{children}</div>
    </div>
  )
}

// usePrefs is the main process's copy, because notifications run with no window open. In
// a browser there's no main process, and this page keeps them for itself.
function usePrefs(): [Prefs, (change: Partial<Prefs>) => void] {
  const bridge = window.omni?.prefs
  const [prefs, setPrefs] = useState<Prefs>(() => (bridge ? DEFAULT_PREFS : load('omni.prefs', DEFAULT_PREFS)))
  useEffect(() => {
    void bridge?.get().then((p) => p && setPrefs(p))
  }, [bridge])
  const change = (next: Partial<Prefs>) => {
    const merged = { ...prefs, ...next }
    setPrefs(merged)
    if (bridge) void bridge.set(merged).then((p) => p && setPrefs(p))
    else save('omni.prefs', merged)
  }
  return [prefs, change]
}

const VIEW_OPTIONS = [
  { value: 'normal', label: 'Normal' },
  { value: 'thinking', label: 'Thinking' },
  { value: 'verbose', label: 'Verbose' },
]

function General({ theme, onTheme }: { theme: ThemeChoice; onTheme: (next: ThemeChoice) => void }) {
  const [prefs, change] = usePrefs()
  const [view, setView] = useState(() => load(DEFAULT_VIEW, 'normal'))
  const scheme = useScheme()
  return (
    <>
      <Head title="General" />
      <section className="look-block" aria-label="Theme">
        <div className="set-label">
          <span>Theme</span>
          <p>Applies as you pick it. Choosing a theme turns off a Toybox skin.</p>
        </div>
        <ThemePicker value={theme} onChange={onTheme} />
        <div className="look-actions">
          <ShareLook theme={scheme === 'dark' && theme === 'system' ? 'dark' : theme === 'system' ? 'light' : theme} />
        </div>
      </section>
      <Row label="Reduce motion" note="Turns off animation, including a skin’s. Your Mac’s own setting does the same.">
        <ReduceMotion />
      </Row>
      <Row label="Transcript view" note="What a session opens with. You can change it in any session from its menu.">
        <Segments
          label="Transcript view"
          value={view}
          options={VIEW_OPTIONS}
          onChange={(next) => {
            setView(next)
            save(DEFAULT_VIEW, next)
          }}
        />
      </Row>
      <Row label="Keep this Mac awake" note="While a session is running. Closing the lid still sleeps it.">
        <Switch label="Keep this Mac awake" on={prefs.keepAwake} onChange={(keepAwake) => change({ keepAwake })} />
      </Row>
      <Row label="On battery too">
        <Switch label="Keep awake on battery" on={prefs.keepAwake && prefs.keepAwakeOnBattery} onChange={(keepAwakeOnBattery) => change({ keepAwakeOnBattery })} />
      </Row>
      <Row label="Version" note="omni’s command line has a copy of its own, and either may have started the daemon.">
        <DaemonVersions />
      </Row>
    </>
  )
}

function ToyboxSection() {
  const loaded = useBundledSkins()
  const look = useLook()
  return (
    <>
      <Head title="Toybox">Seasonal skins that dress up the app. They’re pictures and a few colours, drawn behind and beside your work, never over it. They ship inside the app, and nothing is downloaded.</Head>
      <Row label="Reduce motion" note="Stops a skin’s animation.">
        <ReduceMotion />
      </Row>
      <Toybox loaded={loaded} key={look.skin ?? 'none'} />
    </>
  )
}

function Notifications() {
  const [prefs, change] = usePrefs()
  return (
    <>
      <Head title="Notifications">A notification shows when this window isn’t in front, or that session isn’t open. It has the session’s name and a fixed sentence, never agent text.</Head>
      <Row label="Approvals" note="A session is waiting for you to answer. The badge counts them.">
        <Segments<Level>
          label="Approvals"
          value={prefs.approvals}
          onChange={(approvals) => change({ approvals })}
          options={[
            { value: 'banner', label: 'Banner' },
            { value: 'badge', label: 'Badge' },
            { value: 'off', label: 'Off' },
          ]}
        />
      </Row>
      <Row label="Finished or failed" note="A turn ended. There’s no badge for this, because the badge means blocked on you.">
        <Segments<Prefs['finished']>
          label="Finished or failed"
          value={prefs.finished}
          onChange={(finished) => change({ finished })}
          options={[
            { value: 'banner', label: 'Banner' },
            { value: 'off', label: 'Off' },
          ]}
        />
      </Row>
      <Row label="Sound">
        <Switch label="Sound" on={prefs.sound} onChange={(sound) => change({ sound })} />
      </Row>
      <Row label="Bounce the dock" note="For approvals.">
        <Switch label="Bounce the dock" on={prefs.bounce} onChange={(bounce) => change({ bounce })} />
      </Row>
    </>
  )
}

function Models({ api, onGateways }: { api: SetupApi | undefined; onGateways: () => void }) {
  const agents = useAgents(api)
  const models = useLoaded(api?.models)
  const status = useLoaded(api?.status)
  const [problem, setProblem] = useState<string>()
  const [asking, setAsking] = useState<ModelInfo>()
  const [refreshing, setRefreshing] = useState(false)
  if (!api) return <Offline />

  // Only this asks providers for their lists, so opening the picker sends no key.
  const refresh = async () => {
    setRefreshing(true)
    setProblem(undefined)
    try {
      models.set(await api.refreshModels())
    } catch (e) {
      setProblem(message(e))
    }
    setRefreshing(false)
  }

  // Moving to another backend moves every new session's prompts, so the person sees
  // where to, in the daemon's words, before it happens. As a gateway's own card does.
  const pick = (choice: string) => {
    const [model, backend] = JSON.parse(choice) as [string, string | undefined]
    const picked = models.value?.models?.find((m) => m.model === model && m.backend === backend)
    if (picked?.destination && backend && backend !== models.value?.backend) setAsking(picked)
    else void choose(model, backend)
  }
  const choose = async (model: string, backend?: string) => {
    setAsking(undefined)
    setProblem(undefined)
    try {
      await api.setModel(model, backend)
    } catch (e) {
      setProblem(message(e))
    }
    models.reload()
    status.reload()
  }
  const list = models.value
  const offered = list?.models ?? []
  const chosen = offered.find((m) => m.default)

  return (
    <>
      <Head title="Models & accounts" />
      <Row
        label="Default model"
        note={list?.locked ? 'Set in omni.conf, which wins over this app. Change it there.' : 'What a new session uses. Running sessions keep theirs.'}
      >
        {offered.length > 0 ? (
          <span className="select">
            <select aria-label="Default model" disabled={list?.locked} value={JSON.stringify([chosen?.model ?? '', chosen?.backend])} onChange={(e) => pick(e.target.value)}>
              {!chosen && <option value={JSON.stringify(['', undefined])}>Choose one</option>}
              {groups(list).map((g) => (
                <optgroup key={g.name} label={g.label}>
                  {g.models.map((m) => (
                    <option key={`${m.backend}/${m.model}`} value={JSON.stringify([m.model, m.backend])}>
                      {m.model}
                    </option>
                  ))}
                </optgroup>
              ))}
            </select>
            <Icon name="chevronDown" size={12} />
          </span>
        ) : (
          <span className="set-value">{list ? 'None set up' : '…'}</span>
        )}
      </Row>
      {asking && (
        <div className="gw-ask" role="group" aria-label={`Use ${asking.model}`}>
          <p>{typeset(asking.destination?.text ?? '')}</p>
          <div className="agent-foot">
            <button className="btn primary" onClick={() => void choose(asking.model, asking.backend ?? undefined)}>
              Send prompts here
            </button>
            <button className="btn ghost" onClick={() => setAsking(undefined)}>
              Cancel
            </button>
          </div>
        </div>
      )}
      {list?.destination && (
        <p className="set-note gw-model-note">
          {typeset(list.destination.text)}{' '}
          <button className="link" onClick={onGateways}>
            Gateways
          </button>
        </p>
      )}
      {status.value && !status.value.model.ready && <p className="set-problem">{sentence(status.value.model.problem ?? '')}</p>}
      {(problem || models.problem || status.problem) && <Bad>{problem ?? models.problem ?? status.problem}</Bad>}
      <ModelLists list={list} refreshing={refreshing} onRefresh={() => void refresh()} onGateways={onGateways} />
      {(list?.agents ?? []).length > 0 && (
        <>
          <h4 className="set-sub">Agents</h4>
          <p className="set-note">These run their own sessions on your account and pick their own models, so they aren’t a default. Choose one in New session.</p>
          <ul className="model-agents">
            {(list?.agents ?? []).map((a) => (
              <li key={a.agent}>
                <span className={a.ready ? 'agent-dot on' : 'agent-dot'} />
                <strong>{a.label}</strong> <span>{agentState(a)}</span>
              </li>
            ))}
          </ul>
        </>
      )}

      <h4 className="set-sub">Your own accounts</h4>
      <p className="set-note">Claude Code and Codex can run in omni on the accounts you already have. omni never sees your login.</p>
      {agents.problem && <Bad>{agents.problem}</Bad>}
      <AgentCards api={api} agents={agents.value} onChange={agents.reload} checking={agents.busy} />
    </>
  )
}

// ModelLists says where each provider's models came from, and asks for fresh ones.
function ModelLists({ list, refreshing, onRefresh, onGateways }: { list: ModelListResult | undefined; refreshing: boolean; onRefresh: () => void; onGateways: () => void }) {
  if (!list) return null
  const lines = (list.providers ?? []).map(listLine).filter((l): l is string => !!l)
  const held = heldLine(list)
  return (
    <div className="model-lists">
      {lines.map((l) => (
        <p key={l} className="set-note">
          {typeset(l)}
        </p>
      ))}
      {held && <p className="set-note">{typeset(held)}</p>}
      <div className="agent-foot">
        <button className="btn" disabled={refreshing} onClick={onRefresh}>
          {refreshing ? 'Asking providers…' : 'Refresh model lists'}
        </button>
        <button className="link" onClick={onGateways}>
          Gateways
        </button>
      </div>
    </div>
  )
}

const SERVER_STATE: Record<string, string> = { ready: 'Signed in', 'needs-sign-in': 'Needs sign-in' }

function McpServers({ api }: { api: SetupApi | undefined }) {
  const servers = useLoaded(api?.mcp.list)
  const tokenCommand = withCli('omni mcp token ', useCliPath())
  const [url, setUrl] = useState('')
  const mcp = api?.mcp
  const { reload } = servers
  const flow = useSignIn(mcp, reload)
  const { prompt, busy, problem } = flow

  if (!api || !mcp) return <Offline />

  const begin = (target: string) => flow.begin(target, () => setUrl(''))
  const signOut = (target: string) =>
    flow.act(async () => {
      await mcp.signOut(target)
      reload()
    })

  const list = servers.value
  return (
    <>
      <Head title="MCP servers">Sign-ins for HTTP servers. omni keeps them in the system keychain, each tied to one URL, and a session never sees them.</Head>
      {(problem || servers.problem) && <Bad>{problem ?? servers.problem}</Bad>}

      {prompt ? (
        <SignInAsk flow={flow} prompt={prompt} />
      ) : (
        <form
          className="mcp-add"
          onSubmit={(e) => {
            e.preventDefault()
            if (url.trim()) void begin(url.trim())
          }}
        >
          <input aria-label="Server URL" placeholder="https://mcp.example.com" value={url} spellCheck={false} onChange={(e) => setUrl(e.target.value)} />
          <button className="btn" type="submit" disabled={busy || !url.trim()}>
            Sign in
          </button>
        </form>
      )}

      {list && list.length === 0 && <p className="set-note mcp-empty">No servers yet.</p>}
      {list && list.length > 0 && (
        <div className="mcp-list">
          {list.map((b) => (
            <div key={b.url} className="set-row">
              <div className="set-label">
                <span className="mcp-url">{b.url}</span>
                <p>{[SERVER_STATE[b.state] ?? b.state, b.kind === 'token' ? 'token' : b.authorizationHost].filter(Boolean).join(' · ')}</p>
              </div>
              <div className="set-control mcp-actions">
                {b.state === 'needs-sign-in' && b.kind !== 'token' && (
                  <button className="btn small" disabled={busy || !!prompt} onClick={() => void begin(b.url)}>
                    Sign in
                  </button>
                )}
                <button className="btn small ghost" disabled={busy} onClick={() => void signOut(b.url)}>
                  Sign out
                </button>
              </div>
            </div>
          ))}
        </div>
      )}

      <h4 className="set-sub">A server without sign-in</h4>
      <p className="set-note">A token stays out of this app. Add it in your own terminal, and it never shows on a screen or a command line.</p>
      <div className="agent-cmd mcp-cmd">
        <code>{tokenCommand}&lt;url&gt;</code>
        <Copy text={tokenCommand} label="Copy the command" />
      </div>
    </>
  )
}

const size = (bytes: number) => {
  if (bytes < 1024 * 1024) return `${Math.round(bytes / 1024)} KB`
  if (bytes < 1024 ** 3) return `${(bytes / 1024 ** 2).toFixed(1)} MB`
  return `${(bytes / 1024 ** 3).toFixed(1)} GB`
}

const yesNo = (on: boolean) => (on ? 'On' : 'Off')

function Sandbox({ api }: { api: SetupApi | undefined }) {
  const { value, problem } = useLoaded(api?.settings)
  if (!api) return <Offline />
  return (
    <>
      <Head title="Sandbox & privacy">Set by omni, so there’s nothing to change here.</Head>
      {problem && <Bad>{problem}</Bad>}
      {value && (
        <>
          <Row label="Sandbox" note={value.sandbox.detail ?? undefined}>
            <span className="set-value">{value.sandbox.state === 'available' ? `On${value.sandbox.kind ? ` (${value.sandbox.kind})` : ''}` : 'Not available'}</span>
          </Row>
          <ul className="set-rules">
            {(value.sandbox.rules ?? []).map((rule) => (
              <li key={rule}>{typeset(rule)}</li>
            ))}
          </ul>
          <h4 className="set-sub">What omni keeps</h4>
          <Row label="Where" note="Everything stays on this Mac.">
            <code className="set-path">{value.data.home}</code>
          </Row>
          <Row label="Sessions">
            <span className="set-value">
              {value.data.sessions}, {value.data.partial ? 'at least ' : ''}
              {size(value.data.bytes)}
            </span>
          </Row>
          <Row label="Recording" note="Full model traffic from agents you run through omni. Native sessions always keep their own log.">
            <span className="set-value">{yesNo(value.data.recording)}</span>
          </Row>
          {value.data.recording && (
            <Row label="Keys removed from recordings">
              <span className="set-value">{yesNo(value.data.redact)}</span>
            </Row>
          )}
        </>
      )}
    </>
  )
}
