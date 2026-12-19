import { type ReactNode, useMemo } from 'react'
import type { Scenario } from '../../fixtures'
import { relative, sessionLabel, stateOf } from '@ergonlabs/omni-client'
import { FAILED, Icon, StateMark } from './Icon'
import { useStored } from './useView'

export type SessionListItem = Pick<Scenario, 'id' | 'project' | 'session' | 'unread' | 'failed'>

type Props = {
  items: SessionListItem[]
  selected: string | undefined
  onSelect: (id: string) => void
  onNew?: () => void
  onSearch?: () => void
  onHome?: () => void // back to the page with nothing open
  homeOn?: boolean
  onSchedules?: () => void
  schedulesNeed?: number // schedules that are off and wait for the person
  schedulesOn?: boolean // the schedules screen is the one showing
  onHide?: () => void
  over?: boolean // floating over the session, in a narrow window
  numbers?: ReadonlyMap<string, number>
  device?: string
  connected?: boolean
  footer: ReactNode
  onSettings?: () => void
}

export const needsYou = (s: SessionListItem) => s.session.state === 'requires_action' || !!s.session.stuckWriter || !!s.failed

export function Sidebar({ items, selected, onSelect, onNew, onSearch, onHome, homeOn, onSchedules, schedulesOn, schedulesNeed = 0, onHide, over, numbers, device = 'this Mac', connected = true, footer, onSettings }: Props) {
  const [closed, setClosed] = useStored<string[]>('omni.closedProjects', [])
  const attention = items.filter(needsYou)
  const rest = useMemo(() => items.filter((s) => !needsYou(s)), [items])
  const projects = [...new Set(rest.map((s) => s.project))]

  const row = (s: SessionListItem, nested = false) => (
    <SessionRow key={s.id} item={s} on={s.id === selected} nested={nested} number={numbers?.get(s.id)} onClick={() => onSelect(s.id)} />
  )
  // Children sit under their parent, from Session.parent. A child whose parent isn't
  // listed here stands on its own, so nothing can go missing.
  const tree = (list: SessionListItem[]) => {
    const ids = new Set(list.map((s) => s.id))
    const childOf = (s: SessionListItem) => (s.session.parent && ids.has(s.session.parent.session) ? s.session.parent.session : undefined)
    return list
      .filter((s) => !childOf(s))
      .map((s) => {
        const children = list.filter((c) => childOf(c) === s.id)
        return (
          <div key={s.id}>
            {row(s)}
            {children.length > 0 && <div className="row-kids">{children.map((c) => row(c, true))}</div>}
          </div>
        )
      })
  }

  return (
    <aside className={over ? 'side over' : 'side'} aria-label="Sessions">
      <div className="side-bar">
        {onHide && (
          <button className="icon-btn" aria-label="Hide the sidebar" title="Hide the sidebar  ⌘B" onClick={onHide}>
            <Icon name="panelLeft" />
          </button>
        )}
      </div>
      <div className="side-top">
        {onHome && (
          <button className={homeOn ? 'act on' : 'act'} aria-current={homeOn ? 'page' : undefined} onClick={onHome}>
            <Icon name="home" size={15} />
            <span>Home</span>
          </button>
        )}
        <button className="act" data-keys="⌘N" onClick={onNew}>
          <Icon name="plus" size={15} />
          <span>New session</span>
        </button>
        <button className="act search" data-keys="⌘K" onClick={onSearch}>
          <Icon name="search" size={15} />
          <span>Search</span>
        </button>
        {onSchedules && (
          <button className={schedulesOn ? 'act on' : 'act'} aria-current={schedulesOn ? 'page' : undefined} onClick={onSchedules}>
            <Icon name="clock" size={15} />
            <span>Schedules</span>
            {schedulesNeed > 0 && (
              <span className="group-n attn-n" role="img" aria-label={`${schedulesNeed} ${schedulesNeed === 1 ? 'needs' : 'need'} you`}>
                {schedulesNeed}
              </span>
            )}
          </button>
        )}
      </div>
      <nav className="list" aria-label="Session list">
        {attention.length > 0 && (
          <section className="group">
            <h2 className="group-h attn">
              <span>Needs you</span>
              <span className="group-n">{attention.length}</span>
            </h2>
            {attention.map((s) => row(s))}
          </section>
        )}
        {projects.map((p) => {
          const shut = closed.includes(p)
          const inProject = rest.filter((s) => s.project === p)
          const running = shut && inProject.filter((s) => s.session.state === 'running').length
          return (
            <section key={p} className="group">
              <h2 className="group-h">
                <button aria-expanded={!shut} onClick={() => setClosed(shut ? closed.filter((c) => c !== p) : [...closed, p])}>
                  <span className="group-name">{p}</span>
                  <Icon name={shut ? 'chevronRight' : 'chevronDown'} size={10} />
                </button>
                {running ? <span className="group-n run">{running} running</span> : null}
              </h2>
              {!shut && tree(inProject)}
            </section>
          )
        })}
        {items.length === 0 && <p className="side-empty">Sessions you start show here, by folder.</p>}
      </nav>
      <div className="foot">
        <span className={connected ? 'foot-dot' : 'foot-dot off'} role="img" aria-label={connected ? 'Connected' : 'Not connected'} />
        <span className="foot-name" title={device}>
          {connected ? 'omni is ready' : 'Not connected'}
        </span>
        {onSettings && (
          <button className="icon-btn" aria-label="Settings" title="Settings  ⌘," onClick={onSettings}>
            <Icon name="sliders" size={15} />
          </button>
        )}
        {footer}
      </div>
    </aside>
  )
}

function SessionRow({ item, on, nested, number, onClick }: { item: SessionListItem; on: boolean; nested: boolean; number?: number; onClick: () => void }) {
  const { session } = item
  const state = item.failed ? FAILED : stateOf(session)
  const stopped = session.state === 'idle' && session.lastTurn?.outcome === 'stopped'
  const label = sessionLabel(session)
  const when = relative(session.lastActivityAtMs)
  return (
    <button className={`row${on ? ' on' : ''}${nested ? ' nested' : ''}${item.unread ? ' unread-row' : ''}`} aria-current={on ? 'true' : undefined} onClick={onClick} title={`${label}\n${state.word} · ${when}`}>
      <StateMark state={state} />
      <span className="row-name">{label}</span>
      {item.unread && <span className="unread" role="img" aria-label="Unread" />}
      {session.tainted && (
        <span className="row-flag" role="img" aria-label="Tainted" title="Tainted">
          <Icon name="shieldOff" size={13} />
        </span>
      )}
      {session.kind.startsWith('wrapped') && (
        <span className="row-note" role="img" aria-label="Terminal" title="Running in a terminal">
          <Icon name="terminal" size={13} />
        </span>
      )}
      {stopped && <span className="hint">stopped</span>}
      {number !== undefined && <span className="hint">⌘{number}</span>}
      {number === undefined && !stopped && <span className="row-time">{when}</span>}
    </button>
  )
}
