import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import type { Change, Loosening, Project } from '@ergonlabs/omni-client'
import { Icon } from './Icon'
import { message } from './McpSignIn'
import { Bad, Head, Offline, Switch } from './ui'
import {
  allowedWords,
  attempt,
  current,
  dirty,
  envNames,
  GROUPS,
  initial,
  inheritedLine,
  LAYERS,
  load,
  MCP_FIELDS,
  methodWords,
  MODEL_FIELDS,
  nameKey,
  namesUnder,
  type Current,
  type Field,
  type Loaded,
  type Outcome,
  type Problem,
  type ProjectConfigApi,
  type Write,
  timeOf,
  toml,
} from './projectEdit'

// Settings for one project, over project.config.*. Every value is the daemon's: this
// draws the text it holds, says which layer each effective value came from, and sends what
// was typed. The daemon's refusals show beside the field they are about. A change it says
// loosens what sessions may do is asked about first, in words, and only sent with `confirm`
// after a yes. The Sharing section waits on the daemon.

type Ask = { title: string; loosened: Loosening[]; run: Write }

export function ProjectSettings({ api, project }: { api: ProjectConfigApi | undefined; project?: string }) {
  const [projects, setProjects] = useState<Project[]>()
  const [picked, setPicked] = useState<string>()
  const [loaded, setLoaded] = useState<Loaded>()
  const [history, setHistory] = useState<Change[]>()
  const [problem, setProblem] = useState<string>()
  const [drafts, setDrafts] = useState<Record<string, string>>({})
  const [errors, setErrors] = useState<Record<string, string>>({})
  const [top, setTop] = useState<string>()
  const [done, setDone] = useState<string>()
  const [busy, setBusy] = useState(false)
  const [ask, setAsk] = useState<Ask>()
  const asking = useRef<HTMLDivElement>(null)

  useEffect(() => {
    void api?.projects().then(setProjects, (e: unknown) => setProblem(message(e)))
  }, [api])

  const id = picked ?? (project && projects?.some((p) => p.id === project) ? project : projects?.[0]?.id)
  const ref = useMemo(() => (id ? { projectId: id } : undefined), [id])

  const reload = useCallback(async () => {
    if (!api || !ref) return
    try {
      const [res, changes] = await Promise.all([api.get(ref), api.history(ref)])
      setLoaded(load(res))
      setHistory(changes)
      setProblem(undefined)
    } catch (e) {
      setProblem(message(e))
    }
  }, [api, ref])

  useEffect(() => {
    setLoaded(undefined)
    setHistory(undefined)
    setDrafts({})
    setErrors({})
    setTop(undefined)
    setDone(undefined)
    setAsk(undefined)
    void reload()
  }, [reload])

  useEffect(() => {
    if (ask) asking.current?.scrollIntoView?.({ block: 'nearest' })
  }, [ask])

  if (!api) return <Offline />

  const rev = loaded?.res.rev ?? 0

  // commit makes a write, first without confirm. What it was about is `key`, where an
  // error is shown; a write of the whole file has none.
  async function commit(title: string, key: string | undefined, run: Write, confirmed: boolean): Promise<void> {
    setBusy(true)
    setTop(undefined)
    if (key) setErrors((e) => omit(e, key))
    const outcome: Outcome = await attempt(run, confirmed)
    setBusy(false)
    if (outcome.done) {
      setAsk(undefined)
      if (key) setDrafts((d) => omit(d, key))
      setDone(outcome.note)
      await reload()
    } else if ('ask' in outcome) {
      // Asked already with a yes in hand, and still asked: the daemon wants more than was
      // agreed to, so say so and ask again with what it now says.
      setAsk({ title, loosened: outcome.ask, run })
    } else if ('stale' in outcome) {
      setAsk(undefined)
      setTop('These settings changed since you opened them, so nothing was written. They’re shown again as they are now: make the change again if you still want it.')
      setDrafts({})
      await reload()
    } else {
      setAsk(undefined)
      show(key, outcome.problem)
    }
  }

  function show(key: string | undefined, p: Problem) {
    if (key) setErrors((e) => ({ ...e, [key]: p.message }))
    else setTop(p.message)
  }

  const save = (field: Pick<Field, 'kind' | 'label'> & { key: string }, text: string) => {
    if (!ref) return
    const value = toml(field, text)
    void commit(`Change ${field.label}`, field.key, (confirm) => api.set(ref, field.key, value, rev, confirm), false)
  }
  const reset = (key: string, label: string) => {
    if (!ref) return
    void commit(`Reset ${label}`, key, (confirm) => api.unset(ref, key, rev, confirm), false)
  }
  const replaceAll = (text: string) => {
    if (!ref) return
    void commit('Replace the settings', undefined, (confirm) => api.replace(ref, text, rev, confirm), false)
  }

  const shownProject = projects?.find((p) => p.id === id)
  const keys = loaded ? [...loaded.byKey.keys()] : []
  const fieldProps = (field: Field) => {
    const cur = loaded ? current(loaded, field.key) : undefined
    return cur ? { field, cur, text: drafts[field.key] ?? initial(field, cur), error: errors[field.key], busy, onText: (t: string) => setDrafts((d) => ({ ...d, [field.key]: t })), onSave: () => save(field, drafts[field.key] ?? initial(field, cur)), onReset: () => reset(field.key, field.label) } : undefined
  }

  return (
    <>
      <Head title="This project">What every session in the project starts with, native and wrapped, across all its folders. They’re yours: no repository, model or session can write them.</Head>
      {problem && <Bad>{problem}</Bad>}
      {projects && projects.length === 0 && <p className="set-note">No projects yet. A project is made when you start a session in a folder.</p>}
      {projects && projects.length > 1 && (
        <div className="set-row">
          <div className="set-label">
            <span>Project</span>
          </div>
          <div className="set-control">
            <div className="select">
              <select aria-label="Project" value={id} onChange={(e) => setPicked(e.target.value)}>
                {projects.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name}
                  </option>
                ))}
              </select>
            </div>
          </div>
        </div>
      )}
      {projects && projects.length === 1 && shownProject && <p className="set-note pj-name">{shownProject.name}</p>}

      {top && <Bad>{top}</Bad>}
      {ask && (
        <div ref={asking}>
          <ConfirmLoosening
            ask={ask}
            projectName={shownProject?.name}
            busy={busy}
            onCancel={() => setAsk(undefined)}
            onAllow={() => void commit(ask.title, undefined, ask.run, true)}
          />
        </div>
      )}
      {done && !ask && (
        <p className="pj-done" role="status">
          Saved. {done}
        </p>
      )}

      {loaded && (
        <>
          {loaded.res.note && !loaded.res.settings && !(loaded.res.entries ?? []).length && <p className="set-note">{loaded.res.note}</p>}
          {(loaded.res.tightened ?? []).length > 0 && (
            <div className="pj-tight" role="note">
              <strong>Kept tighter</strong>
              <p>These only ever tighten, so a lower layer’s stricter value stays in force.</p>
              <ul>
                {(loaded.res.tightened ?? []).map((t) => (
                  <li key={t.key}>
                    <code>{t.key}</code>: this project asks for {t.wanted}, but {t.by} keeps {t.kept}.
                  </li>
                ))}
              </ul>
            </div>
          )}

          {GROUPS.map((g) => (
            <section key={g.id} aria-label={g.title}>
              <h4 className="set-sub">{g.title}</h4>
              {g.note && <p className="set-note">{g.note}</p>}
              {g.fields.map((fld) => {
                const p = fieldProps(fld)
                return p && <FieldRow key={fld.key} {...p} />
              })}
              {g.id === 'sandbox' && <EnvSet keys={keys} fieldProps={fieldProps} save={save} busy={busy} />}
            </section>
          ))}

          <Tables
            title="MCP servers"
            note="Limits on the MCP servers sessions in this project use. A server is named as it is in your omni.conf."
            prefix="mcp"
            fields={MCP_FIELDS}
            names={namesUnder('mcp', keys)}
            fieldProps={fieldProps}
          />
          <Tables
            title="Per-model limits"
            note="For models matching a pattern, such as claude-*."
            prefix="models"
            fields={MODEL_FIELDS}
            names={namesUnder('models', keys)}
            fieldProps={fieldProps}
          />

          <AsText text={loaded.res.settings} rev={rev} busy={busy} unread={[...loaded.toml.unread]} onReplace={replaceAll} />
          <History changes={history} />
          <Sharing />
        </>
      )}
      {!loaded && !problem && id && <p className="set-note">Reading the project’s settings…</p>}
    </>
  )
}

const omit = <T,>(o: Record<string, T>, key: string): Record<string, T> => {
  const { [key]: _gone, ...rest } = o
  return rest
}

type FieldProps = {
  field: Field
  cur: Current
  text: string
  error?: string
  busy: boolean
  onText: (t: string) => void
  onSave: () => void
  onReset: () => void
}

// Where a value comes from, in a chip. The title carries the daemon's own source, such as
// the file and line.
export function Source({ cur }: { cur: Current }) {
  const layer = cur.inProject ? 'project' : cur.layer
  return (
    <span className={`pj-src pj-${layer}`} title={cur.source}>
      {LAYERS[layer] ?? layer}
    </span>
  )
}

export function FieldRow({ field, cur, text, error, busy, onText, onSave, onReset }: FieldProps) {
  const id = `pj-${field.key}`
  const changed = dirty(field, cur, text)
  const inherited = inheritedLine(field, cur)
  const frozen = cur.unread
  const err = error ? `${id}-err` : undefined
  return (
    <div className="set-row pj-row" data-key={field.key}>
      <div className="set-label">
        <label htmlFor={id}>{field.label}</label>
        <p>
          <Source cur={cur} />
          {inherited !== undefined && <span className="pj-inherits"> {inherited}</span>}
          {field.note && <span> {field.note}</span>}
        </p>
        {frozen && <p className="pj-frozen">This key is written in a form this screen can’t edit. Change it under Edit as text.</p>}
        {error && (
          <p className="pj-err" id={err} role="alert">
            <Icon name="alert" size={13} />
            <span>{error}</span>
          </p>
        )}
      </div>
      <div className="set-control pj-control">
        <Control field={field} id={id} text={text} disabled={busy || frozen} describedBy={err} onText={onText} />
        {changed && (
          <button className="btn small primary" disabled={busy || frozen} onClick={onSave}>
            Save
          </button>
        )}
        {cur.inProject && !changed && (
          <button className="btn small ghost" disabled={busy} onClick={onReset} title="Take this out of the project’s settings, so the value comes from the layer below">
            Reset to inherited
          </button>
        )}
      </div>
    </div>
  )
}

function Control({ field, id, text, disabled, describedBy, onText }: { field: Field; id: string; text: string; disabled: boolean; describedBy?: string; onText: (t: string) => void }) {
  switch (field.kind) {
    case 'bool':
      return <Switch label={field.label} on={text === 'true'} onChange={(on) => !disabled && onText(on ? 'true' : 'false')} />
    case 'choice':
      return (
        <div className="select">
          <select id={id} value={text} disabled={disabled} aria-describedby={describedBy} aria-invalid={!!describedBy} onChange={(e) => onText(e.target.value)}>
            {text === '' && <option value="">Not set</option>}
            {(field.choices ?? []).map((c) => (
              <option key={c.value} value={c.value}>
                {c.label}
              </option>
            ))}
          </select>
        </div>
      )
    case 'lines':
      return <textarea id={id} className="pj-lines" rows={Math.min(6, Math.max(2, text.split('\n').length))} value={text} placeholder={field.placeholder} spellCheck={false} disabled={disabled} aria-describedby={describedBy} aria-invalid={!!describedBy} onChange={(e) => onText(e.target.value)} />
    default:
      return (
        <input
          id={id}
          className={field.kind === 'int' || field.kind === 'number' ? 'pj-num' : 'pj-text'}
          value={text}
          placeholder={field.placeholder}
          spellCheck={false}
          inputMode={field.kind === 'int' ? 'numeric' : field.kind === 'number' ? 'decimal' : undefined}
          disabled={disabled}
          aria-describedby={describedBy}
          aria-invalid={!!describedBy}
          onChange={(e) => onText(e.target.value)}
        />
      )
  }
}

// A table that takes a name (an MCP server, a model pattern). The names are the ones the
// project or a lower layer already has, and a new one is added by name.
function Tables({ title, note, prefix, fields, names, fieldProps }: { title: string; note: string; prefix: string; fields: Field[]; names: string[]; fieldProps: (f: Field) => FieldProps | undefined }) {
  const [added, setAdded] = useState<string[]>([])
  const [name, setName] = useState('')
  const all = [...new Set([...names, ...added])]
  return (
    <section aria-label={title}>
      <h4 className="set-sub">{title}</h4>
      <p className="set-note">{note}</p>
      {all.map((n) => (
        <div key={n} className="pj-table">
          <h5>{n}</h5>
          {fields.map((fld) => {
            const keyed: Field = { ...fld, key: `${prefix}.${nameKey(n)}.${fld.key}` }
            const p = fieldProps(keyed)
            return p && <FieldRow key={keyed.key} {...p} />
          })}
        </div>
      ))}
      <form
        className="mcp-add pj-add"
        onSubmit={(e) => {
          e.preventDefault()
          const n = name.trim()
          if (n && !all.includes(n)) setAdded([...added, n])
          setName('')
        }}
      >
        <input aria-label={`Add to ${title}`} placeholder={prefix === 'mcp' ? 'server name' : 'model pattern'} value={name} spellCheck={false} onChange={(e) => setName(e.target.value)} />
        <button className="btn" type="submit" disabled={!name.trim()}>
          Add
        </button>
      </form>
    </section>
  )
}

// Variables set for commands: sandbox.env.set.<NAME>, a value each.
function EnvSet({ keys, fieldProps, save, busy }: { keys: string[]; fieldProps: (f: Field) => FieldProps | undefined; save: (f: Pick<Field, 'kind' | 'label'> & { key: string }, t: string) => void; busy: boolean }) {
  const [name, setName] = useState('')
  const [value, setValue] = useState('')
  const names = envNames(keys)
  return (
    <>
      <h4 className="set-sub pj-sub2">Variables set for commands</h4>
      {names.map((n) => {
        const p = fieldProps({ key: `sandbox.env.set.${n}`, label: n, kind: 'text' })
        return p && <FieldRow key={n} {...p} />
      })}
      <form
        className="mcp-add pj-add"
        onSubmit={(e) => {
          e.preventDefault()
          if (!name.trim()) return
          save({ key: `sandbox.env.set.${name.trim()}`, label: name.trim(), kind: 'text' }, value)
          setName('')
          setValue('')
        }}
      >
        <input aria-label="Variable name" placeholder="NAME" value={name} spellCheck={false} onChange={(e) => setName(e.target.value)} />
        <input aria-label="Variable value" placeholder="value" value={value} spellCheck={false} onChange={(e) => setValue(e.target.value)} />
        <button className="btn" type="submit" disabled={busy || !name.trim()}>
          Add
        </button>
      </form>
    </>
  )
}

// What the daemon said the change would loosen, as a question. Allow sends the daemon's
// confirm; Cancel sends nothing, and nothing has changed.
export function ConfirmLoosening({ ask, projectName, busy, onCancel, onAllow }: { ask: Ask; projectName?: string; busy: boolean; onCancel: () => void; onAllow: () => void }) {
  return (
    <section className="pj-confirm" role="alertdialog" aria-labelledby="pj-confirm-h" aria-describedby="pj-confirm-b">
      <h4 id="pj-confirm-h">{ask.title}: this gives sessions more than they had</h4>
      <div id="pj-confirm-b">
        <p>
          If you go ahead, sessions in {projectName ? <strong>{projectName}</strong> : 'this project'} will be allowed:
        </p>
        <ul>
          {ask.loosened.map((l, i) => (
            <li key={`${l.path}-${i}`}>
              <span>{allowedWords(l)}</span>
              <code>
                {l.path}: {l.from} → {l.to}
              </code>
            </li>
          ))}
        </ul>
        {ask.loosened.length === 0 && <p>The daemon asked for a yes without saying what changes, so it can’t be shown. Nothing has been changed.</p>}
        <p className="pj-confirm-note">It takes effect when a session next starts. Every change is logged with what it loosened.</p>
      </div>
      <div className="pj-confirm-actions">
        <button className="btn" onClick={onCancel} autoFocus>
          Cancel
        </button>
        <button className="btn primary" disabled={busy || ask.loosened.length === 0} onClick={onAllow}>
          Allow this
        </button>
      </div>
    </section>
  )
}

// The whole file, for what has no field: [[route]] rules above all, and anything the fields
// above can't write. It goes through project.config.replace, so the daemon checks it and a
// loosening still asks.
export function AsText({ text, rev, busy, unread, onReplace }: { text: string; rev: number; busy: boolean; unread: string[]; onReplace: (text: string) => void }) {
  const [open, setOpen] = useState(false)
  const [draft, setDraft] = useState<string>()
  const shown = draft ?? text
  return (
    <section aria-label="Edit as text">
      <h4 className="set-sub">Edit as text</h4>
      <p className="set-note">
        The settings as TOML, in omni.conf’s names. This is also where [[route]] rules are written. Saving replaces all of them at revision {rev}, and the daemon checks the whole file.
      </p>
      {unread.length > 0 && <p className="set-note pj-frozen">Written in a form the fields above can’t edit: {unread.join(', ')}</p>}
      {!open ? (
        <button className="btn" onClick={() => setOpen(true)}>
          Edit as text
        </button>
      ) : (
        <>
          <textarea className="pj-toml" aria-label="Settings as TOML" rows={12} value={shown} spellCheck={false} onChange={(e) => setDraft(e.target.value)} />
          <div className="pj-toml-actions">
            <button
              className="btn primary"
              disabled={busy || draft === undefined || draft === text}
              onClick={() => {
                if (draft !== undefined) onReplace(draft)
              }}
            >
              Save all
            </button>
            <button
              className="btn ghost"
              onClick={() => {
                setDraft(undefined)
                setOpen(false)
              }}
            >
              Discard
            </button>
          </div>
        </>
      )}
    </section>
  )
}

export function History({ changes }: { changes: Change[] | undefined }) {
  const list = [...(changes ?? [])].reverse()
  return (
    <section aria-label="Change history">
      <h4 className="set-sub">Change history</h4>
      {list.length === 0 && <p className="set-note">No changes yet.</p>}
      {list.length > 0 && (
        <ol className="pj-history">
          {list.map((c) => (
            <li key={c.rev}>
              <div className="pj-h-top">
                <span>{methodWords(c.method)}</span>
                <span className="pj-h-meta">
                  Revision {c.rev} · {timeOf(c.atMs)} · {c.by}
                </span>
              </div>
              {(c.loosened ?? []).length > 0 && (
                <ul>
                  {(c.loosened ?? []).map((l, i) => (
                    <li key={i}>
                      Loosened {l.path}: {l.from} → {l.to}
                      {c.confirmed ? ', confirmed' : ''}
                    </li>
                  ))}
                </ul>
              )}
            </li>
          ))}
        </ol>
      )}
    </section>
  )
}

// Sharing waits on the daemon. This is its place, and it does nothing.
export function Sharing(): ReactNode {
  return (
    <section aria-label="Sharing" className="pj-sharing">
      <h4 className="set-sub">Sharing</h4>
      <p className="set-note">Sharing a project’s settings with other people isn’t here yet. Until it is, these settings are yours alone.</p>
    </section>
  )
}
