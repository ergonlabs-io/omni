import { useEffect, useRef, useState } from 'react'
import { newMsgId, type ModelListResult, type Session, type SessionModelsResult } from '@ergonlabs/omni-client'
import { Menu, type MenuEntry } from './Menu'
import { groups, withSight } from './models'

// ModelApi is a session's model menu: what it can switch to, and the switch. Both are
// the daemon's (session.models and session.setModel), so nothing here guesses which
// models a session can take.
export type ModelApi = {
  list: () => Promise<SessionModelsResult>
  set: (model: string, clientMsgId: string) => Promise<Session>
}

// What a switch does, said where it's chosen.
export const SWITCH_NOTE = 'Applies from your next message. The new model starts its own prompt cache.'

// menuEntries is the menu: models under their provider, the session's own ticked, and
// the effort config sets for it. A session that can't switch offers nothing to pick.
export function menuEntries(menu: SessionModelsResult, pick: (model: string) => void): MenuEntry[] {
  if (!menu.switchable) return [{ type: 'heading', label: menu.reason ?? 'This session can’t change its model.' }]
  const list = { models: menu.models ?? [], providers: menu.providers ?? [] } as unknown as ModelListResult
  const out: MenuEntry[] = []
  for (const g of groups(list)) {
    out.push({ type: 'heading', label: g.label })
    for (const m of g.models) {
      out.push({ type: 'item', label: withSight(m.model, m.images), checked: m.model === menu.current, onSelect: () => m.model !== menu.current && pick(m.model) })
    }
  }
  if (out.length === 0) out.push({ type: 'heading', label: 'omni has no other model for this session.' })
  out.push({ type: 'separator' })
  out.push({ type: 'heading', label: `Effort: ${menu.effort || 'the model’s default'} (from omni.conf)` })
  out.push({ type: 'heading', label: SWITCH_NOTE })
  return out
}

// afterSwitch is the menu once the daemon has switched: the model is the one the
// session it returned is on, which a switch made elsewhere at the same moment may
// have changed from the one picked here.
export function afterSwitch(menu: SessionModelsResult, s: Session): SessionModelsResult {
  const current = s.model || menu.current
  return { ...menu, current, models: (menu.models ?? []).map((m) => ({ ...m, default: m.model === current })) }
}

// Unread is the model when the menu couldn't be read: still named, with why, and a way
// to ask again.
export function Unread({ label, problem, retry }: { label: string; problem: string; retry: () => void }) {
  return (
    <>
      <span>{label}</span>
      <span className="warn" role="alert" title={problem}>
        {' '}
        Couldn’t load the models: {problem}{' '}
        <button type="button" className="link" onClick={retry}>
          Try again
        </button>
      </span>
    </>
  )
}

type Props = {
  session: Session
  shown: string | undefined // what the session ran on last, until the daemon says
  api?: ModelApi
  offline?: boolean
}

// ModelMenu is the model in the composer's facts. On a native session it opens the
// models the session could go on with; on a wrapped one it names the model the agent
// chose, and says why it can't be changed here.
export function ModelMenu({ session, shown, api, offline }: Props) {
  const [menu, setMenu] = useState<SessionModelsResult>()
  const [problem, setProblem] = useState<string>()
  const [busy, setBusy] = useState(false)
  const [unread, setUnread] = useState<string>()
  const [attempt, setAttempt] = useState(0)
  // One id per choice, kept through a failure, so trying again can't switch twice.
  const pending = useRef<{ model: string; id: string }>(undefined)

  useEffect(() => {
    if (!api || offline) return
    let current = true
    setUnread(undefined)
    api.list().then(
      (got) => {
        if (current) setMenu(got)
      },
      (e: unknown) => {
        if (!current) return
        setMenu(undefined) // the model is still shown, with why the menu isn't
        setUnread(e instanceof Error ? e.message : String(e))
      },
    )
    return () => {
      current = false
    }
  }, [api, offline, session.id, session.model, attempt])

  const label = (menu?.switchable ? menu.current : undefined) ?? shown ?? 'No model'
  if (api && !offline && !menu && unread) {
    return <Unread label={label} problem={unread} retry={() => setAttempt((n) => n + 1)} />
  }
  if (!api || !menu || !menu.switchable) {
    return <span title={menu?.reason ?? undefined}>{label}</span>
  }

  const pick = (model: string) => {
    if (pending.current?.model !== model) pending.current = { model, id: newMsgId() }
    const { id } = pending.current
    setBusy(true)
    setProblem(undefined)
    api
      .set(model, id)
      .then(
        (s) => {
          pending.current = undefined
          setMenu(afterSwitch(menu, s))
        },
        (e: unknown) => setProblem(e instanceof Error ? e.message : String(e)),
      )
      .finally(() => setBusy(false))
  }

  return (
    <>
      <Menu
        label="Model"
        title={SWITCH_NOTE}
        trigger={
          <span>
            {label}
            {busy ? '…' : ' ▾'}
          </span>
        }
        entries={offline || busy ? [{ type: 'heading', label: offline ? 'Not connected to omni.' : 'Switching…' }] : menuEntries(menu, pick)}
      />
      {problem && (
        <span className="warn" role="alert">
          {problem}
        </span>
      )}
    </>
  )
}
