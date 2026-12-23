import { useCallback, useEffect, useRef, useState, type FormEvent } from 'react'
import type { BudgetCaps, KeyAddResult, KeyListResult, KeyScopeParams, ModelListResult, Project } from '@ergonlabs/omni-client'
import { Gateways, QuickConnect, type GatewayApi } from './Gateways'
import type { GatewayListResult } from '@ergonlabs/omni-client'
import { Icon } from './Icon'
import { message, typeset } from './McpSignIn'
import { type AddForm, covers, disableIn, dollars, enableIn, everyProject, type KeysApi, onlyIn, type ProviderRow, providerRows, scopeWords, submitKey } from './keys'
import { Bad, Segments, useOnReturn } from './ui'

// One place that answers what sessions can call, and with whose key: a row per provider
// omni can use, then the gateways. Everything that decides anything is the daemon's.
// A key is typed into a field React never holds, read once as it's sent through the
// main process to key.add, and the field is emptied then.

export type Focus = { provider?: string; project?: string; gateway?: string } // gateway: the one whose key to replace

type Props = {
  keys: KeysApi
  gateways: GatewayApi
  models?: () => Promise<ModelListResult>
  project?: string // the project the person is in, which "this project" means
  focus?: Focus // where a session's missing key sent them
  onStart?: () => void // opens New session, once a model is set up
}

export function Providers({ keys, gateways, models, project: here, focus, onStart }: Props) {
  const [connected, setConnected] = useState(0) // the gateway list below is read again after a connect
  const [gatewayList, setGatewayList] = useState<GatewayListResult>()
  const [list, setList] = useState<KeyListResult>()
  const [catalog, setCatalog] = useState<ModelListResult>()
  const [listed, setProjects] = useState<Project[]>() // undefined until the daemon says
  const projects = listed ?? []
  const [problem, setProblem] = useState<string>()
  const [adding, setAdding] = useState<string | undefined>(focus?.gateway ? undefined : focus?.provider)
  const [offer, setOffer] = useState<KeyAddResult>() // the first key, and its spend cap
  const project = focus?.project ?? here

  const reload = useCallback(
    () =>
      keys.list().then(
        (next) => {
          setList(next)
          setProblem(undefined)
        },
        (e: unknown) => setProblem(message(e)),
      ),
    [keys],
  )
  const reloadCatalog = useCallback(() => void models?.().then(setCatalog, () => {}), [models])
  useEffect(() => void reload(), [reload])
  useEffect(reloadCatalog, [reloadCatalog])
  useOnReturn(reload)
  useOnReturn(reloadCatalog)
  useEffect(() => void keys.projects().then(setProjects, () => {}), [keys])

  const rows = providerRows(list, catalog)
  const added = (r: KeyAddResult) => {
    setAdding(undefined)
    if (r.first) setOffer(r)
    void reload()
  }

  return (
    <>
      <header className="set-head">
        <h3>AI services</h3>
        <p>What omni’s own sessions can call, and with whose key. Claude Code and Codex use their own accounts, in AI models.</p>
      </header>
      <QuickConnect api={gateways} list={gatewayList} onChanged={() => setConnected((n) => n + 1)} onStart={onStart} />
      {problem && <Bad>{typeset(problem)}</Bad>}
      {list?.problem && <Bad>{typeset(list.problem)}</Bad>}
      {!list && !problem && <p className="set-note">Checking…</p>}

      {list && (
        <div className="prov-list" role="list" aria-label="Providers">
          {rows.map((r) =>
            r.kind === 'key' ? (
              <KeyRow
                key={r.name}
                row={r}
                api={keys}
                project={project}
                projects={projects}
                noProjects={listed?.length === 0}
                adding={adding === r.name}
                onAdd={() => setAdding(r.name)}
                onCancel={() => setAdding(undefined)}
                onAdded={added}
                onChange={reload}
              />
            ) : (
              <ConfigRow key={r.name} row={r} />
            ),
          )}
        </div>
      )}
      {list?.kept && <p className="set-note prov-kept">{typeset(list.kept)}</p>}

      {offer && <CapOffer api={keys} budget={offer.budget} first onDone={() => setOffer(undefined)} onSaved={() => void reload()} />}
      {list && !offer && (list.keys ?? []).some((k) => k.added) && <DayCap api={keys} budget={list.budget} onSaved={() => void reload()} />}

      <h4 className="set-sub">Company or custom services</h4>
      <Gateways key={connected} api={gateways} embedded onList={setGatewayList} replaceKeyOf={focus?.gateway} />
    </>
  )
}

const day = (at?: string | null) => {
  if (!at) return undefined
  const d = new Date(at)
  return Number.isNaN(d.getTime()) ? undefined : `Key added ${d.toLocaleDateString(undefined, { day: 'numeric', month: 'short' })}`
}

const projectName = (id: string | undefined, projects: Project[]) => projects.find((p) => p.id === id)?.name ?? id

type KeyRowProps = {
  row: Extract<ProviderRow, { kind: 'key' }>
  api: KeysApi
  project?: string
  projects: Project[]
  noProjects?: boolean // the daemon has none, so there's no one project to choose
  adding: boolean
  onAdd: () => void
  onCancel: () => void
  onAdded: (r: KeyAddResult) => void
  onChange: () => Promise<void>
}

export function KeyRow({ row, api, project, projects, noProjects, adding, onAdd, onCancel, onAdded, onChange }: KeyRowProps) {
  const k = row.key
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState<string>()
  const [removing, setRemoving] = useState(false)
  const here = covers(k, project)
  const name = projectName(project, projects)

  const act = async (work: () => Promise<unknown>) => {
    setBusy(true)
    setProblem(undefined)
    try {
      await work()
    } catch (e) {
      setProblem(message(e))
    }
    setBusy(false)
    await onChange()
  }
  const scope = (p: KeyScopeParams) => act(() => api.scope(p))

  return (
    <section className="prov-row" role="listitem" aria-label={row.label}>
      <div className="prov-top">
        <span className={k.added ? 'agent-dot on' : 'agent-dot'} />
        <div className="agent-name">
          <strong>{row.label}</strong>
          <span>{k.added ? (day(k.addedAt) ?? 'Key added') : 'No key'}</span>
        </div>
        {k.added && (
          <span className="prov-scope" title="Which projects this key is used in">
            {scopeWords(k, projects)}
          </span>
        )}
        {!adding && !removing && (
          <span className="prov-actions">
            {!k.added && (
              <button className="btn small primary" onClick={onAdd}>
                Add key
              </button>
            )}
            {k.added && !k.allProjects && project && (
              <button className="btn small" disabled={busy} onClick={() => void scope(here ? disableIn(k, project) : enableIn(k, project))}>
                {here ? `Disable in ${name}` : `Enable in ${name}`}
              </button>
            )}
            {k.added && (
              <button className="btn small" disabled={busy} onClick={() => void scope(k.allProjects ? onlyIn(k, project) : everyProject(k))}>
                {k.allProjects ? (project ? `Only ${name}` : 'Stop using everywhere') : 'Every project'}
              </button>
            )}
            {k.added && (
              <button className="btn small ghost" onClick={onAdd}>
                Replace
              </button>
            )}
            {k.added && (
              <button className="btn small ghost" onClick={() => setRemoving(true)}>
                Remove
              </button>
            )}
          </span>
        )}
      </div>

      {k.added && !k.allProjects && (k.projects ?? []).length > 1 && (
        <ul className="prov-projects" aria-label={`Projects ${row.label} covers`}>
          {(k.projects ?? []).map((p) => (
            <li key={p.id}>
              <span>{p.name || projectName(p.id, projects)}</span>
              <button className="icon-btn" aria-label={`Disable in ${p.name || p.id}`} disabled={busy} onClick={() => void scope(disableIn(k, p.id))}>
                <Icon name="x" size={12} />
              </button>
            </li>
          ))}
        </ul>
      )}
      {k.added && !k.allProjects && !project && <p className="agent-note">Open a session in a project to enable this key there.</p>}

      {adding && <AddKey api={api} provider={k.provider} label={row.label} replacing={k.added} project={project} projects={projects} noProjects={noProjects} onCancel={onCancel} onAdded={onAdded} />}
      {removing && (
        <div className="gw-ask" role="group" aria-label={`Remove the ${row.label} key`}>
          <p>Remove your {row.label} key from the keychain? It covers {scopeWords(k, projects).toLowerCase()}. A session using it stops at its next turn.</p>
          <div className="agent-foot">
            <button className="btn danger" disabled={busy} onClick={() => void act(() => api.remove(k.provider)).then(() => setRemoving(false))}>
              Remove
            </button>
            <button className="btn ghost" onClick={() => setRemoving(false)}>
              Keep it
            </button>
          </div>
        </div>
      )}
      {problem && <Bad>{typeset(problem)}</Bad>}
    </section>
  )
}

const STATE: Record<string, string> = { ready: 'Ready', held: 'Waiting for real keys', no_credential: 'Needs a key', unusable: 'Can’t be used' }

// ConfigRow is a provider omni.conf sets up, such as a server on this machine. It takes
// no key here.
export function ConfigRow({ row }: { row: Extract<ProviderRow, { kind: 'config' }> }) {
  const p = row.provider
  const what = p.kind === 'family' ? 'omni can’t keep a key for it yet' : 'Set up in your own settings file, so it’s changed there'
  return (
    <section className="prov-row" role="listitem" aria-label={row.label}>
      <div className="prov-top">
        <span className={p.state === 'ready' ? 'agent-dot on' : p.state === 'held' ? 'agent-dot wait' : 'agent-dot'} />
        <div className="agent-name">
          <strong>{row.label}</strong>
          <span>{what}</span>
        </div>
        <span className="prov-scope">{STATE[p.state] ?? p.state}</span>
      </div>
      {p.detail && <p className="agent-note">{typeset(p.detail)}</p>}
    </section>
  )
}

type AddProps = {
  api: KeysApi
  provider: string
  label: string
  replacing: boolean
  project?: string
  projects: Project[]
  noProjects?: boolean
  onCancel: () => void
  onAdded: (r: KeyAddResult) => void
}

export function AddKey({ api, provider, label, replacing, project, projects, noProjects, onCancel, onAdded }: AddProps) {
  // The key's field is uncontrolled: React state never holds what's typed.
  const field = useRef<HTMLInputElement>(null)
  const [picked, setScope] = useState<AddForm['scope']>()
  // One project is the narrower choice, so it's the default wherever there is one.
  const scope = picked ?? (noProjects && !project ? 'all' : 'project')
  const [chosen, setChosen] = useState<string | undefined>(project)
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState<string>()

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setProblem(undefined)
    const got = await submitKey(api.add, { provider, scope, project: chosen }, field.current)
    setBusy(false)
    if (got.result) onAdded(got.result)
    else setProblem(got.problem)
  }

  const thisOne = project ? `This project (${projectName(project, projects)})` : 'One project'
  return (
    <form className="prov-add" onSubmit={(e) => void submit(e)} aria-label={`${replacing ? 'Replace' : 'Add'} the ${label} key`}>
      <div className="gw-line gw-typed">
        <input
          ref={field}
          type="password"
          aria-label={`${label} API key`}
          placeholder={`${label} API key`}
          autoComplete="off"
          spellCheck={false}
          autoFocus
          data-1p-ignore
          onCopy={(e) => e.preventDefault()}
          onCut={(e) => e.preventDefault()}
        />
      </div>
      <div className="gw-line">
        <span>Use it in</span>
        <Segments<AddForm['scope']>
          label="Use it in"
          value={scope}
          options={[
            { value: 'project', label: thisOne },
            { value: 'all', label: 'Every project' },
          ]}
          onChange={setScope}
        />
      </div>
      {scope === 'project' && !project && (
        <div className="gw-line">
          <label htmlFor={`prov-project-${provider}`}>Project</label>
          <span className="select gw-select">
            <select id={`prov-project-${provider}`} value={chosen ?? ''} onChange={(e) => setChosen(e.target.value || undefined)}>
              <option value="">Choose one</option>
              {projects.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name}
                </option>
              ))}
            </select>
            <Icon name="chevronDown" size={12} />
          </span>
        </div>
      )}
      <p className="gw-hint">{replacing ? 'This replaces the key omni has, and covers what you choose here.' : 'It goes to your keychain, and can’t be shown again.'}</p>
      {problem && <Bad>{typeset(problem)}</Bad>}
      <div className="agent-foot">
        <button className="btn small primary" type="submit" disabled={busy || (scope === 'project' && !chosen)}>
          {busy ? 'Adding…' : replacing ? 'Replace key' : 'Add key'}
        </button>
        <button className="btn small ghost" type="button" onClick={onCancel}>
          Cancel
        </button>
      </div>
    </form>
  )
}

const capText = (n?: number | null) => (n ? String(n) : '')

// CapOffer comes up after the first key: what [budget] allows, and a day's cap.
export function CapOffer({ api, budget, first, onDone, onSaved }: { api: KeysApi; budget: BudgetCaps; first?: boolean; onDone?: () => void; onSaved: () => void }) {
  const [typed, setTyped] = useState(capText(budget.limits.dayMaxDollars))
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState<string>()
  const [caps, setCaps] = useState(budget)
  const locked = caps.locked

  const save = async (e: FormEvent) => {
    e.preventDefault()
    const n = dollars(typed)
    if (typeof n === 'string') return setProblem(n)
    setBusy(true)
    setProblem(undefined)
    try {
      setCaps(await api.setDayCap(n))
      onSaved()
      onDone?.()
    } catch (err) {
      setProblem(message(err))
    }
    setBusy(false)
  }

  return (
    <form className={first ? 'agent-card prov-cap' : 'prov-cap'} onSubmit={(e) => void save(e)} aria-label="Daily spend cap">
      {first && <h4>Set a daily spend cap?</h4>}
      {!first && <h4 className="set-sub">Daily spend cap</h4>}
      <ul className="set-rules">
        {(caps.lines ?? []).map((l) => (
          <li key={l}>{typeset(l)}</li>
        ))}
      </ul>
      <div className="gw-line gw-typed">
        <label htmlFor="prov-cap">Most native sessions may spend in a day, in US dollars</label>
        <input id="prov-cap" inputMode="decimal" className="prov-cap-input" value={typed} readOnly={!!locked} aria-readonly={!!locked} placeholder="No cap" onChange={(e) => setTyped(e.target.value)} />
      </div>
      {locked && <p className="set-problem">{typeset(locked)}</p>}
      {problem && <Bad>{typeset(problem)}</Bad>}
      <div className="agent-foot">
        {!locked && (
          <button className="btn small primary" type="submit" disabled={busy}>
            Save cap
          </button>
        )}
        {first && (
          <button className="btn small ghost" type="button" onClick={onDone}>
            {locked ? 'OK' : 'Not now'}
          </button>
        )}
      </div>
    </form>
  )
}

// DayCap is the same cap, kept on the page once any key is there.
function DayCap({ api, budget, onSaved }: { api: KeysApi; budget: BudgetCaps; onSaved: () => void }) {
  return <CapOffer key={`${budget.limits.dayMaxDollars ?? 0}:${budget.locked ?? ''}`} api={api} budget={budget} onSaved={onSaved} />
}
