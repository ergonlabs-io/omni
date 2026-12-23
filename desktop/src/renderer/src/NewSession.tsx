import { useEffect, useRef, useState } from 'react'
import { type ModelListResult, newMsgId, type Project, RpcError, type StatusResult } from '@ergonlabs/omni-client'
import { Icon } from './Icon'
import { agentState, groups, runsHere, withSight } from './models'
import { useDialog } from './useDialog'

// agent is "claude" or "codex" for that agent, which picks its own model, so a request
// never has both.
// shortFolder is a folder by its last two names, which say which it is without the
// whole path before it. The whole path is on hover.
export function shortFolder(path: string): string {
  const names = path.split('/').filter(Boolean)
  return names.length > 2 ? `…/${names.slice(-2).join('/')}` : path
}

export type NewSessionRequest = { clientMsgId: string; projectId?: string; path?: string; model?: string; agent?: string; prompt?: string }

export type NewSessionApi = {
  projects: Project[]
  pickFolder: () => Promise<string | undefined>
  resolve: (path: string) => Promise<Project | null>
  create: (request: NewSessionRequest) => Promise<void>
  status?: StatusResult
  // models is model.list: what the picker offers, grouped by provider, and the agents a
  // person linked.
  models?: () => Promise<ModelListResult>
}

// What to do next, for the ones a person can fix from here.
const NEXT: Record<string, string> = {
  folder_too_broad: 'Choose a folder inside it, such as a single repository.',
  folder_taken: 'Pick that folder from the list instead.',
  name_taken: 'Choose a different folder, or rename the other folder.',
}

const CHOOSE = '__choose__'
// The picker's own choices, beside models: the default, an agent, or a name typed in.
const DEFAULT = '__default__'
const OTHER = '__other__'
const AGENT = 'agent:'

type Props = {
  api: NewSessionApi
  onClose: () => void
  start?: { path?: string; problem?: string; next?: string; agent?: string; prompt?: string } // prompt: an example's words, to change or send
  preview?: boolean // in the gallery, where taking focus would scroll the page
  onConnect?: (prompt: string) => void // opens where a model is connected
}

// NewSession is a small dialog over whatever you were doing (§4.3 of docs/design.md).
// Its picker offers the models new sessions can run, grouped by provider, and Claude
// Code and Codex once linked, which start with session.create { agent } on the person's
// own login.
export function NewSession({ api, onClose, start, preview, onConnect }: Props) {
  const [projectId, setProjectId] = useState<string | undefined>(start?.path ? undefined : api.projects[0]?.id)
  const [path, setPath] = useState(start?.path)
  const [resolved, setResolved] = useState<Project | null | undefined>(start?.path ? null : undefined)
  const [model, setModel] = useState('')
  const [prompt, setPrompt] = useState(start?.prompt ?? '')
  const [problem, setProblem] = useState(start?.problem)
  const [next, setNext] = useState(start?.next)
  const [busy, setBusy] = useState(false)
  const [list, setList] = useState<ModelListResult>()
  const [agent, setAgent] = useState(start?.agent)
  const [typing, setTyping] = useState(false)
  const msgId = useRef<string>(undefined) // kept through a failure, so a retry can't make two
  const latest = useRef(api) // a repeat of the command would move what counts as new
  latest.current = api
  const dialog = useRef<HTMLDivElement>(null)
  useDialog(dialog, onClose, preview)

  const project = api.projects.find((p) => p.id === projectId) ?? (resolved ? resolved : undefined)
  const fallback = project?.defaults.model || api.status?.model.default
  const changed = () => {
    msgId.current = undefined
    setProblem(undefined)
    setNext(undefined)
  }

  useEffect(() => {
    let current = true
    latest.current.models?.().then((got) => current && setList(got), () => {}) // nothing to offer, and a typed name still works
    return () => {
      current = false
    }
  }, [])

  const agents = list?.agents ?? []
  const chosenAgent = agents.find((a) => a.agent === agent)
  // A new session takes a model and not a backend, so it's offered what new sessions run on.
  const offered = groups(list, runsHere(list))
  const known = offered.some((g) => g.models.some((m) => m.model === model))
  const picked = agent ? AGENT + agent : typing || (model && !known) ? OTHER : model || DEFAULT
  const pick = (value: string) => {
    changed()
    setTyping(value === OTHER)
    setAgent(value.startsWith(AGENT) ? value.slice(AGENT.length) : undefined)
    setModel(value === OTHER || value === DEFAULT || value.startsWith(AGENT) ? '' : value)
  }

  const choose = async () => {
    const picked = await api.pickFolder()
    if (!picked) return
    changed()
    setProjectId(undefined)
    setPath(picked)
    setResolved(undefined)
    try {
      setResolved(await api.resolve(picked))
    } catch (e) {
      setProblem(e instanceof Error ? e.message : String(e))
    }
  }

  const create = async () => {
    if (busy || (!projectId && !path) || (agent && !chosenAgent?.ready)) return
    msgId.current ??= newMsgId()
    setBusy(true)
    setProblem(undefined)
    setNext(undefined)
    try {
      await api.create({
        clientMsgId: msgId.current,
        projectId,
        path: projectId ? undefined : path,
        model: agent ? undefined : model.trim() || undefined,
        agent,
        prompt: prompt.trim() || undefined,
      })
      onClose()
    } catch (e) {
      setProblem(e instanceof Error ? e.message : String(e))
      setNext(e instanceof RpcError ? NEXT[e.code ?? ''] : undefined)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="scrim" onMouseDown={onClose}>
      <div ref={dialog} className="sheet new" role="dialog" aria-modal="true" aria-label="New session" tabIndex={-1} onMouseDown={(e) => e.stopPropagation()}>
        <h3>New session</h3>
        <textarea
            className="sheet-prompt"
            autoFocus={!preview}
            rows={4}
            value={prompt}
            placeholder="What should it work on? You can leave this empty."
            aria-label="Prompt"
            onChange={(e) => {
              changed()
              setPrompt(e.target.value)
            }}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
                e.preventDefault()
                void create()
              }
            }}
          />
        <div className="sheet-row">
          <label>
            Folder
            <span className="select">
              <select
                title={projectId ? undefined : path}
                value={projectId ?? ''}
                onChange={(e) => {
                  if (e.target.value === CHOOSE) {
                    void choose()
                    return
                  }
                  changed()
                  setProjectId(e.target.value || undefined)
                  setPath(undefined)
                  setResolved(undefined)
                }}
              >
                {!projectId && <option value="">{path ? shortFolder(path) : 'Pick a folder'}</option>}
                {api.projects.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name}
                  </option>
                ))}
                <option value={CHOOSE}>Choose folder…</option>
              </select>
              <Icon name="chevronDown" size={12} />
            </span>
          </label>
          <label>
            Runs on
            <span className="select">
              <select aria-label="Runs on" value={picked} onChange={(e) => pick(e.target.value)}>
                <option value={DEFAULT}>{fallback ? `Default · ${fallback}` : 'Default'}</option>
                {offered.map((g) => (
                  <optgroup key={g.name} label={g.label}>
                    {g.models.map((m) => (
                      <option key={m.model} value={m.model}>
                        {withSight(m.model, m.images)}
                      </option>
                    ))}
                  </optgroup>
                ))}
                {agents.length > 0 && (
                  <optgroup label="Agents">
                    {agents.map((a) => (
                      <option key={a.agent} value={AGENT + a.agent}>
                        {a.ready ? a.label : `${a.label} · ${agentState(a)}`}
                      </option>
                    ))}
                  </optgroup>
                )}
                <option value={OTHER}>Another model…</option>
              </select>
              <Icon name="chevronDown" size={12} />
            </span>
          </label>
        </div>
        {picked === OTHER && (
          <label>
            Model
            <input
              className="mono"
              value={model}
              autoFocus={!preview}
              placeholder={fallback || 'Name a model'}
              aria-label="Model"
              onChange={(e) => {
                changed()
                setModel(e.target.value)
              }}
            />
          </label>
        )}
        {!agent && !model.trim() && api.status && !fallback && (
          <div className="new-nomodel">
            <p className="hint-line">omni has no default model, so this session needs one named.</p>
            {onConnect && (
              <button className="btn small" type="button" onClick={() => onConnect(prompt)}>
                Connect a model
              </button>
            )}
          </div>
        )}
        {path && resolved === null && <p className="hint-line">omni will remember this folder.</p>}
        {path && resolved && <p className="hint-line">This folder is already in {resolved.name}.</p>}
        {chosenAgent && (
          <p className="sheet-note">
            {chosenAgent.ready
              ? `It runs on your account, under ${chosenAgent.label}’s own permission rules, not omni’s sandbox, and picks its own model.`
              : `${chosenAgent.label} can’t start: ${agentState(chosenAgent).toLowerCase()}.${chosenAgent.state === 'signed_out' ? ` Sign in to ${chosenAgent.label} first (see AI models in Settings), then try again.` : ''}`}
          </p>
        )}
        {problem && (
          <div className="known-bad" role="alert">
            <Icon name="alert" size={14} />
            <div>
              {problem}
              {next && <div className="known-next">{next}</div>}
            </div>
          </div>
        )}
        <div className="sheet-foot">
          <button className="btn ghost" onClick={onClose}>
            Cancel
          </button>
          <button className="btn primary" disabled={busy || (!projectId && !path) || (!!agent && !chosenAgent?.ready)} onClick={() => void create()}>
            Create
          </button>
        </div>
      </div>
    </div>
  )
}
