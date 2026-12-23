import { useCallback, useEffect, useState, type ReactNode } from 'react'
import type { AgentStatus } from '@ergonlabs/omni-client'
import { Copy } from './Copy'
import { Icon } from './Icon'
import { message } from './McpSignIn'
import type { SetupApi } from './Settings'

export function Head({ title, children }: { title: string; children?: ReactNode }) {
  return (
    <header className="set-head">
      <h3>{title}</h3>
      {children && <p>{children}</p>}
    </header>
  )
}

export function Segments<T extends string>({ label, value, options, onChange }: { label: string; value: T; options: { value: T; label: string }[]; onChange: (next: T) => void }) {
  return (
    <div className="seg" role="radiogroup" aria-label={label}>
      {options.map((o) => (
        <button key={o.value} type="button" role="radio" aria-checked={o.value === value} className={o.value === value ? 'on' : undefined} onClick={() => onChange(o.value)}>
          {o.label}
        </button>
      ))}
    </div>
  )
}

export function Switch({ label, on, onChange }: { label: string; on: boolean; onChange: (next: boolean) => void }) {
  return <button className={on ? 'switch on' : 'switch'} role="switch" aria-checked={on} aria-label={label} onClick={() => onChange(!on)} />
}

export function Offline() {
  return <p className="set-note">Reconnecting to omni, so this can’t show yet.</p>
}

export function Bad({ children }: { children: ReactNode }) {
  return (
    <div className="known-bad" role="alert">
      <Icon name="alert" size={14} />
      <div>{children}</div>
    </div>
  )
}

// useOnReturn runs reload when the window comes back, which is when someone has just been
// to their terminal: what they changed there, such as a service they added, shows
// without opening the page again.
export function useOnReturn(reload: () => void) {
  useEffect(() => {
    window.addEventListener('focus', reload)
    return () => window.removeEventListener('focus', reload)
  }, [reload])
}

// useLoaded runs a read now and whenever reload is called, and keeps the last answer
// through a failure.
export function useLoaded<T>(read: (() => Promise<T>) | undefined): { value?: T; problem?: string; reload: () => void; busy: boolean; set: (v: T) => void } {
  const [value, setValue] = useState<T>()
  const [problem, setProblem] = useState<string>()
  const [busy, setBusy] = useState(false)
  const reload = useCallback(() => {
    if (!read) return
    setBusy(true)
    read().then(
      (v) => {
        setValue(v)
        setProblem(undefined)
        setBusy(false)
      },
      (e: unknown) => {
        setProblem(message(e))
        setBusy(false)
      },
    )
  }, [read])
  useEffect(reload, [reload])
  useOnReturn(reload)
  return { value, problem, reload, busy, set: setValue }
}

export function useAgents(api: SetupApi | undefined) {
  const read = useCallback(() => (api ? api.agents() : Promise.resolve([])), [api])
  return useLoaded(api ? read : undefined)
}

export function AgentCards({ api, agents, onChange, checking }: { api: SetupApi; agents: AgentStatus[] | undefined; onChange: () => void; checking: boolean }) {
  if (!agents) return <p className="set-note">Checking…</p>
  return (
    <div className="agent-cards">
      {agents.map((a) => (
        <AgentCard key={a.name} api={api} agent={a} onChange={onChange} checking={checking} />
      ))}
    </div>
  )
}

const stateLine = (a: AgentStatus) => {
  switch (a.state) {
    case 'not_installed':
      return 'Not installed'
    case 'signed_out':
      return 'Not signed in'
    case 'signed_in':
      return ['Signed in', a.method, a.plan].filter(Boolean).join(' · ')
    default:
      return 'Didn’t say whether it’s signed in'
  }
}

function AgentCard({ api, agent: a, onChange, checking }: { api: SetupApi; agent: AgentStatus; onChange: () => void; checking: boolean }) {
  const [problem, setProblem] = useState<string>()
  const [busy, setBusy] = useState(false)
  const signedIn = a.state === 'signed_in'
  const installed = a.state !== 'not_installed'

  const link = async (linked: boolean) => {
    setBusy(true)
    setProblem(undefined)
    try {
      await api.link(a.name, linked)
    } catch (e) {
      setProblem(message(e))
    }
    setBusy(false)
    onChange()
  }

  return (
    <section className="agent-card" aria-label={a.label}>
      <div className="agent-top">
        <span className={signedIn ? 'agent-dot on' : 'agent-dot'} />
        <div className="agent-name">
          <strong>{a.label}</strong>
          <span>{stateLine(a)}</span>
        </div>
        {a.version && <span className="agent-version">{a.version}</span>}
      </div>

      {!installed && <p className="agent-note">Install {a.label}, then check again.</p>}
      {installed && !signedIn && (
        <>
          <p className="agent-note">Sign in to {a.label} first, then come back and check again.</p>
          <details className="agent-details">
            <summary>Details</summary>
            <p className="agent-note">{a.label} signs in from Terminal. Open Terminal and run this:</p>
            <div className="agent-cmd">
              <code>{a.login}</code>
              <Copy text={a.login} label="Copy the command" />
            </div>
          </details>
        </>
      )}
      {signedIn && (
        <p className="agent-note">
          {a.linked ? 'In use in omni. It runs' : 'It would run'} on your account, under {a.label}’s own permission rules, not omni’s sandbox.
          {a.linked && ' Start it from New session.'}
        </p>
      )}
      {problem && <Bad>{problem}</Bad>}

      <div className="agent-foot">
        {signedIn && !a.linked && (
          <button className="btn primary" disabled={busy} onClick={() => void link(true)}>
            Use {a.label} in omni
          </button>
        )}
        {a.linked && (
          <button className="btn ghost" disabled={busy} onClick={() => void link(false)}>
            Stop using in omni
          </button>
        )}
        {!signedIn && (
          <button className="btn" disabled={checking} onClick={onChange}>
            Check again
          </button>
        )}
      </div>
    </section>
  )
}

