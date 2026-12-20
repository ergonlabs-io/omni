import { useEffect, useMemo, useRef, useState } from 'react'
import { changes, type LogState, type StatusResult } from '@ergonlabs/omni-client'
import { AsksPaused } from './asksPaused'
import { canStop } from './Composer'
import type { Target } from './found'
import { Inspector } from './Inspector'
import { type Actions, type Far, type SessionModel, SessionView } from './SessionView'
import type { Panes } from './useView'

type Props = {
  model: SessionModel
  log: LogState
  actions: Actions
  active?: boolean
  keys?: boolean // off in the gallery, where every frame would hear them
  inspector?: boolean
  offline?: boolean
  openFile?: string
  panes?: Panes
  status?: StatusResult
  target?: Target | undefined
  far?: Far | undefined
}

export function sameBut<T extends object>(key: keyof T, a: T, b: T): boolean {
  return (Object.keys(b) as (keyof T)[]).every((k) => k === key || a[k] === b[k])
}

// useSettled keeps the same log while only streamed text has changed, so that dozens of
// pieces a second redraw the one line they're for and not a whole transcript.
function useSettled(log: LogState): LogState {
  const held = useRef(log)
  if (!sameBut('provisional', held.current, log)) held.current = log
  return held.current
}

// SessionFrame is one session's view and inspector, and the keys that act on it.
export function SessionFrame({ model, log: live, actions, active = true, keys = true, inspector = true, offline, openFile, panes, status, target, far }: Props) {
  const log = useSettled(live)
  const files = useMemo(() => changes(log), [log])
  const [diffPath, setDiffPath] = useState(openFile)
  const open = canStop(model.session)
  // Stopping lasts until the turn really has, because it doesn't end on the click. It's
  // kept here so the button, Esc, ⌘. and the browser's Stop all count.
  const [stopping, setStopping] = useState(model.stuckStop ?? false)
  useEffect(() => {
    if (!open) setStopping(false)
  }, [open])
  const stop = () => {
    setStopping(true)
    return actions.stop().catch((e: unknown) => {
      setStopping(false)
      throw e
    })
  }

  useEffect(() => {
    if (!active || !keys) return
    const onKey = (e: KeyboardEvent) => {
      if (!(e.metaKey || e.ctrlKey)) return
      if (e.key === '.' && open && !offline) {
        e.preventDefault()
        void stop().catch(() => {})
      } else if (e.shiftKey && e.key.toLowerCase() === 'd') {
        e.preventDefault()
        setDiffPath((at) => at ?? files[0]?.path)
      } else if (e.shiftKey && e.key.toLowerCase() === 'b' && panes && actions.browser) {
        e.preventDefault()
        panes.toggleBrowser()
      } else if (e.shiftKey && e.key.toLowerCase() === 'e' && panes && actions.document) {
        e.preventDefault()
        panes.toggleDocument()
      }
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [active, keys, open, offline, actions, files, panes])

  const rail = inspector && (
    <Inspector session={model.session} project={model.project} log={log} files={files} over={panes?.railOver} onOpenFile={setDiffPath} />
  )

  return (
    <AsksPaused.Provider value={model.pausedUntil}>
      <SessionView
        model={model}
        log={log}
        streaming={live.provisional}
        actions={{ ...actions, stop }}
        stopping={stopping}
        files={files}
        diffPath={diffPath}
        onDiffPath={setDiffPath}
        active={active}
        keys={keys}
        offline={offline}
        rail={rail}
        panes={panes}
        status={status}
        target={target}
        far={far}
      />
    </AsksPaused.Provider>
  )
}
