import { type ReactNode, useMemo, useState } from 'react'
import { type ChangedFile, enforcementLabel, formatTokens, isKind, type LogState, type Session } from '@ergonlabs/omni-client'
import { Copy } from './Copy'
import { Icon, type IconName } from './Icon'
import { lastModel } from './lastModel'
import { costWords } from './money'
import { changeSummary } from './changeWords'
import { Stat } from './Rows'
import { TodoCard } from './SessionView'
import { sentence } from './sentence'
import { WHERE, wrappedWhere } from './wrappedWhere'

const CHANGE_LABELS: Record<string, string> = { add: 'Added', delete: 'Deleted', modify: 'Modified', move: 'Moved', copy: 'Copied', binary: 'Binary' }

type Props = {
  session: Session
  project: string
  log: LogState
  files: ChangedFile[]
  over?: boolean // floating over the session, in a narrow window
  onOpenFile?: (path: string) => void
}

// The rail: what the session is, how full it is, what it changed and what it's doing, all
// at a glance. Nothing here opens by itself or takes focus (§4.7 of docs/design.md).
export function Inspector({ session, project, log, files, over, onOpenFile }: Props) {
  const tasks = useMemo(() => log.rows.flatMap((r) => (isKind(r.item, 'task') ? [r.item] : [])), [log])
  const todo = useMemo(() => {
    const row = log.rows.findLast((r) => isKind(r.item, 'todo'))
    return row && isKind(row.item, 'todo') ? (row.item.steps ?? []) : []
  }, [log])
  const done = todo.filter((s) => s.status === 'completed').length
  const context = latestUsage(log)
  const model = lastModel(log, session.model)
  const where = wrappedWhere(session)
  const percent = context?.size ? Math.min(100, Math.round((context.used / context.size) * 100)) : undefined
  const enforced = session.folderEnforcement === 'sandbox'
  const folders = session.folders ?? []
  const cost = costWords(session.spend?.usd)

  return (
    <aside className={over ? 'rail over' : 'rail'} aria-label="Session details">
      <Card title="About this session">
        <Fact icon="project" title={project}>
          {project}
        </Fact>
        {folders.map((f) => (
          <Fact key={f.path} icon="folder" title={f.path} after={f.access === 'rw' ? undefined : <span className="tag">{f.access}</span>} mono>
            <Path path={f.path} />
          </Fact>
        ))}
        <Fact icon={enforced ? 'shield' : 'shieldOff'} title={enforced ? undefined : 'Only as strong as the agent’s own controls'}>
          <span className={enforced ? undefined : 'warn'}>{sentence(enforcementLabel(session.folderEnforcement))}</span>
        </Fact>
        {where && <Fact icon="terminal">{WHERE[where]}</Fact>}
        {cost && (
          <Fact icon="session" title="What this session has cost, at the model’s list price">
            {sentence(cost)} so far
          </Fact>
        )}
        <TechDetails>
          <Fact icon="model" title={model} mono>
            {model ?? 'No model'}
          </Fact>
          <Fact icon="session" title={session.id} after={<Copy text={session.id} label="Copy session ID" />} mono>
            {session.id}
          </Fact>
          {context && <Fact icon="session">{formatTokens(context.used)} tokens used so far</Fact>}
        </TechDetails>
      </Card>

      {context && (
        <Card title="Conversation" summary={percent === undefined ? undefined : `${percent}% full`} fixed>
          {percent !== undefined && (
            <div className="meter" role="img" aria-label={`The conversation is ${percent}% full`}>
              <span style={{ width: `${percent}%` }} />
            </div>
          )}
        </Card>
      )}

      {files.length === 0 ? (
        <Card title="Changes" summary="None yet" fixed />
      ) : (
        <Card title="Changes" summary={changeSummary(files)}>
          {log.windowStart > 0 && <p className="empty">Only the loaded history is counted.</p>}
          {files.map((f) => (
            <button key={f.path} className="file" title={`${CHANGE_LABELS[f.change] ?? f.change}: ${f.path}`} onClick={() => onOpenFile?.(f.path)}>
              <FileName path={f.path} />
              {f.putBack ? <span className="tag">put back</span> : f.change === 'move' ? <span className="tag">moved</span> : f.change === 'delete' ? <span className="tag">deleted</span> : <Stat added={f.added} removed={f.removed} />}
            </button>
          ))}
        </Card>
      )}

      {/* While a turn is open the plan is pinned under the latest message. */}
      {todo.length > 0 && !log.turnOpen && (
        <Card title="Plan" summary={`${done}/${todo.length}`}>
          <TodoCard steps={todo} flat />
        </Card>
      )}

      {tasks.length > 0 && (
        <Card title="Tasks" summary={String(tasks.length)}>
          {tasks.map((t) => (
            <Fact key={t.taskId} icon="terminal" after={<span className="tag">{t.state}</span>}>
              {t.taskKind}
            </Fact>
          ))}
        </Card>
      )}
    </aside>
  )
}

// TechDetails folds away what only someone debugging wants: ids, the model's name, counts.
function TechDetails({ children }: { children: ReactNode }) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <button className="rail-more" aria-expanded={open} onClick={() => setOpen(!open)}>
        <Icon name={open ? 'chevronDown' : 'chevronRight'} size={10} />
        Details
      </button>
      {open && children}
    </>
  )
}

function Card({ title, summary, fixed, children }: { title: string; summary?: ReactNode; fixed?: boolean; children?: ReactNode }) {
  const [open, setOpen] = useState(true)
  const head = (
    <>
      <span className="rail-title">{title}</span>
      {!fixed && <Icon name={open ? 'chevronDown' : 'chevronRight'} size={10} />}
      {summary !== undefined && <span className="rail-summary">{summary}</span>}
    </>
  )
  return (
    <section className="rail-card">
      {fixed ? (
        <div className="rail-head">{head}</div>
      ) : (
        <button className="rail-head" aria-expanded={open} onClick={() => setOpen(!open)}>
          {head}
        </button>
      )}
      {open && children && <div className="rail-body">{children}</div>}
    </section>
  )
}

function Fact({ icon, title, after, mono, children }: { icon: IconName; title?: string; after?: ReactNode; mono?: boolean; children: ReactNode }) {
  return (
    <div className="fact">
      <Icon name={icon} size={14} />
      <span className={mono ? 'fact-text mono' : 'fact-text'} title={title}>
        {children}
      </span>
      {after}
    </div>
  )
}

// A long path keeps its last part, which is the part you recognise.
function Path({ path }: { path: string }) {
  const at = path.lastIndexOf('/', path.length - 2)
  return (
    <span className="path">
      <span className="path-dir">{path.slice(0, at + 1)}</span>
      <span className="path-end">{path.slice(at + 1)}</span>
    </span>
  )
}

function FileName({ path }: { path: string }) {
  const at = path.lastIndexOf('/')
  return (
    <span className="file-name">
      <span>{path.slice(at + 1)}</span>
      {at > 0 && <span className="file-dir">{path.slice(0, at)}</span>}
    </span>
  )
}

function latestUsage(log: LogState): { used: number; size?: number } | undefined {
  for (let i = log.rows.length - 1; i >= 0; i--) {
    const item = log.rows[i]?.item
    if (item?.kind === 'usage') {
      const context = item.context as { used?: number; size?: number | null } | null | undefined
      if (context?.used !== undefined) return { used: context.used, size: context.size ?? undefined }
    }
  }
  return undefined
}
