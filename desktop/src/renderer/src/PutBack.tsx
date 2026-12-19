import { useState } from 'react'
import type { Outcome } from '@ergonlabs/omni-client'
import { baseName } from './document'
import { Icon, Spinner } from './Icon'
import { failWords, type Part, planParts, planState, type PutBackApi, type PutBackTarget, resultLine, resultParts } from './putBackApi'
import { Stat } from './Rows'
import { changeSummary, moveGroups, moveLine } from './changeWords'

// A file a turn's diff names, as the card lists it.
export type TurnFile = { path: string; change: string; from?: string | null; added?: number | null; removed?: number | null; putBack?: boolean }

const CHANGE_WORDS: Record<string, string> = { add: 'made', delete: 'deleted', move: 'moved', copy: 'copied', binary: 'changed', modify: 'changed' }

// How many files the card lists before it says how many more.
const SHOWN = 6

// Where a put back is: asking the daemon what would happen, showing it, doing it, done.
export type Phase =
  | { at: 'checking' }
  | { at: 'plan'; plan: Outcome }
  | { at: 'working' }
  | { at: 'done'; result: Outcome; undone?: boolean }
  | { at: 'failed'; why: string }

type Props = {
  turn: string
  files: TurnFile[]
  api?: PutBackApi
  // Why it can't be done now, such as a turn still running.
  held?: string
  // A phase to show, for the gallery and tests.
  shown?: { target: PutBackTarget; phase: Phase }
  // The files a put back has taken back since, as the log says.
  back?: ReadonlySet<string>
}

// check asks what a put back would do: the first step, which changes nothing.
export const check = (api: PutBackApi, t: PutBackTarget): Promise<Phase> =>
  api.preview(t).then(
    (plan): Phase => ({ at: 'plan', plan }),
    (e: unknown): Phase => ({ at: 'failed', why: failWords(e) }),
  )

// apply does it, once the person has seen the plan and said so.
export const apply = (api: PutBackApi, t: PutBackTarget, force: boolean): Promise<Phase> =>
  api.run(t, force).then(
    (result): Phase => ({ at: 'done', result }),
    (e: unknown): Phase => ({ at: 'failed', why: failWords(e) }),
  )

// undoPutBack takes the files back to how the put back found them.
export const undoPutBack = (api: PutBackApi, checkpoint: string): Promise<Phase> =>
  api.undo(checkpoint).then(
    (result): Phase => ({ at: 'done', result, undone: true }),
    (e: unknown): Phase => ({ at: 'failed', why: failWords(e) }),
  )

// TurnChanges is a turn's files at its end, with a way to put back what it did: the
// whole turn, or one file. Nothing happens until the person has seen what will.
export function TurnChanges({ turn, files: all, api, held, shown, back }: Props) {
  // What a put back has taken back since is marked, and counts as put back.
  const files = back ? all.map((f) => (back.has(f.path) ? { ...f, putBack: true } : f)) : all
  const [open, setOpen] = useState(false)
  const [target, setTarget] = useState<PutBackTarget | undefined>(shown?.target)
  const [phase, setPhase] = useState<Phase | undefined>(shown?.phase)
  if (files.length === 0) return null
  const busy = phase?.at === 'checking' || phase?.at === 'working'
  const can = !!api && !held && !busy

  const ask = (t: PutBackTarget) => {
    if (!api) return
    setTarget(t)
    setPhase({ at: 'checking' })
    void check(api, t).then(setPhase)
  }
  const go = (force: boolean) => {
    if (!api || !target) return
    setPhase({ at: 'working' })
    void apply(api, target, force).then(setPhase)
  }
  const undo = (checkpoint: string) => {
    if (!api) return
    setPhase({ at: 'working' })
    void undoPutBack(api, checkpoint).then(setPhase)
  }
  const close = () => {
    setPhase(undefined)
    setTarget(undefined)
  }

  // Files moved to one place are one row, whose files are a click away.
  // A moved file put back since is back where it was, so it is listed on its own.
  const groups = moveGroups(files.filter((f) => !f.putBack))
  const rest = files.filter((f) => f.change !== 'move' || f.putBack)
  const shownFiles = open ? rest : rest.slice(0, SHOWN)
  const still = files.filter((f) => !f.putBack)
  const added = still.reduce((n, f) => n + (f.added ?? 0), 0)
  const removed = still.reduce((n, f) => n + (f.removed ?? 0), 0)
  const allBack = still.length === 0
  return (
    <div className="tool-block putback" role="group" aria-label="What this turn changed">
      <div className="putback-head">
        <Icon name="diff" size={14} />
        <span className="t">{changeSummary(files)}</span>
        <Stat added={added} removed={removed} />
        <button className="btn small" disabled={!can || allBack} title={allBack ? 'Everything this turn changed is put back' : (held ?? 'See what goes back, then decide')} onClick={() => ask({ turn })}>
          <Icon name="undo" size={13} />
          Put back what this turn changed
        </button>
      </div>
      <ul className="putback-files">
        {groups.map((g) => (
          <MovedRows key={g.to} group={g} target={target} can={can} held={held} ask={ask} turn={turn} />
        ))}
        {shownFiles.map((f) => (
          <li key={f.path} className={target?.path === f.path ? 'on' : undefined}>
            <span className="putback-file" title={f.path}>
              <span className="putback-name">{baseName(f.path)}</span>
              {f.path !== baseName(f.path) && <span className="putback-dir">{f.path.slice(0, -baseName(f.path).length - 1)}</span>}
            </span>
            <span className="putback-change">{f.putBack ? 'put back' : (CHANGE_WORDS[f.change] ?? 'changed')}</span>
            <button className="btn ghost small" disabled={!can || f.putBack} aria-label={`Put back ${f.path}`} title={f.putBack ? 'Already put back' : (held ?? `Put back ${f.path} as it was before this turn`)} onClick={() => ask({ turn, path: f.path })}>
              Put back this file
            </button>
          </li>
        ))}
      </ul>
      {rest.length > SHOWN && (
        <button className="btn ghost small putback-more" onClick={() => setOpen(!open)}>
          {open ? 'Show fewer' : `Show ${rest.length - SHOWN} more`}
        </button>
      )}
      {held && !phase && <p className="putback-quiet">{held}</p>}
      {phase && target && <Panel target={target} phase={phase} offline={!api} onGo={go} onUndo={undo} onClose={close} />}
    </div>
  )
}

// MovedRows is the files a turn moved to one folder: a line that says so, and under it
// each file from where it was to where it is.
function MovedRows({ group, target, can, held, ask, turn }: { group: ReturnType<typeof moveGroups>[number]; target?: PutBackTarget; can: boolean; held?: string; ask: (t: PutBackTarget) => void; turn: string }) {
  const [open, setOpen] = useState(group.files.length === 1)
  return (
    <li className="putback-group">
      <button className="putback-moved" aria-expanded={open} onClick={() => setOpen(!open)}>
        <Icon name={open ? 'chevronDown' : 'chevronRight'} size={10} />
        <span className="putback-name">{moveLine(group)}</span>
      </button>
      {open && (
        <ul className="putback-moves">
          {group.files.map((f) => (
            <li key={f.path} className={target?.path === f.path ? 'on' : undefined}>
              <span className="putback-file" title={`${f.from} → ${f.path}`}>
                <span className="putback-name">{baseName(f.from)}</span>
                <span className="putback-dir">{dirLabel(f.from)} → {dirLabel(f.path)}</span>
              </span>
              <button className="btn ghost small" disabled={!can || f.putBack} aria-label={`Put back ${f.path}`} title={f.putBack ? 'Already moved back' : (held ?? `Move ${f.path} back to where it was`)} onClick={() => ask({ turn, path: f.path })}>
                Put back this file
              </button>
            </li>
          ))}
        </ul>
      )}
    </li>
  )
}

// dirLabel is the folder a path is in, in a person's words.
const dirLabel = (p: string) => (p.includes('/') ? p.slice(0, p.lastIndexOf('/')) : 'top folder')

function Panel({ target, phase, offline, onGo, onUndo, onClose }: { target: PutBackTarget; phase: Phase; offline: boolean; onGo: (force: boolean) => void; onUndo: (checkpoint: string) => void; onClose: () => void }) {
  const what = target.path ? baseName(target.path) : 'what this turn changed'
  if (phase.at === 'checking' || phase.at === 'working') {
    return (
      <div className="putback-panel" role="status">
        <Spinner size={14} /> {phase.at === 'checking' ? 'Checking what would change…' : 'Putting back…'}
      </div>
    )
  }
  if (phase.at === 'failed') {
    return (
      <div className="putback-panel bad" role="alert">
        <p>{phase.why}</p>
        <div className="putback-acts">
          <button className="btn" onClick={onClose}>
            Close
          </button>
        </div>
      </div>
    )
  }
  if (phase.at === 'plan') {
    const state = planState(phase.plan)
    if (state.nothing) {
      return (
        <div className="putback-panel" role="status">
          <p>Nothing to put back: {target.path ? 'this file is' : 'these files are'} already as before this turn.</p>
          <div className="putback-acts">
            <button className="btn" autoFocus onClick={onClose}>
              Close
            </button>
          </div>
        </div>
      )
    }
    return (
      <div className="putback-panel" role="alertdialog" aria-label={`Put back ${what}`}>
        <p className="putback-lead">{state.blocked ? `Some files can’t be put back yet, so nothing has changed.` : `Putting back ${what} will change these files:`}</p>
        <Parts parts={planParts(phase.plan)} />
        {state.blocked && state.forcible && (
          <p className="putback-quiet">Putting back anyway overwrites those changes. omni keeps a copy of what it overwrites first, so you can undo it.</p>
        )}
        <div className="putback-acts">
          <button className="btn ghost" autoFocus onClick={onClose}>
            Cancel
          </button>
          {!state.blocked && (
            <button className="btn primary" disabled={offline} onClick={() => onGo(false)}>
              Put back
            </button>
          )}
          {state.blocked && state.forcible && (
            <button className="btn danger" disabled={offline} onClick={() => onGo(true)}>
              Put back anyway
            </button>
          )}
        </div>
      </div>
    )
  }
  const { result, undone } = phase
  const left = resultParts(result)
  return (
    <div className={result.reverted ? 'putback-panel' : 'putback-panel bad'} role="status" aria-label="Put back result">
      <p className="putback-lead">{undone ? (result.reverted ? 'Undone: the files are as they were before you put them back.' : resultLine(result)) : resultLine(result)}</p>
      {left.length > 0 && <Parts parts={left} />}
      {result.reverted && !undone && (result.trashed?.length ?? 0) > 0 && <p className="putback-quiet">Files in the Trash stay there until you empty it.</p>}
      <div className="putback-acts">
        {result.reverted && !undone && !result.repeat && result.undo && (
          <button className="btn ghost" disabled={offline} onClick={() => onUndo(result.undo!)}>
            Undo
          </button>
        )}
        <button className="btn" autoFocus onClick={onClose}>
          Done
        </button>
      </div>
    </div>
  )
}

const SHOWN_PATHS = 8

function Parts({ parts }: { parts: Part[] }) {
  return (
    <>
      {parts.map((p) => (
        <section key={p.text} className={`putback-part ${p.tone}`}>
          <h4>{p.text}</h4>
          <ul>
            {p.paths.slice(0, SHOWN_PATHS).map((x) => (
              <li key={x.path}>
                <code>{x.path}</code>
                {x.why && <span className="putback-why">: {x.why}</span>}
              </li>
            ))}
            {p.paths.length > SHOWN_PATHS && <li className="putback-quiet">and {p.paths.length - SHOWN_PATHS} more</li>}
          </ul>
        </section>
      ))}
    </>
  )
}
