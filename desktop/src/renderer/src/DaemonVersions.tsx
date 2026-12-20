import { useCallback, useEffect, useState } from 'react'
import type { DaemonStatus } from '../../main/refresh'

// Two copies of omni can be on one Mac: this app's, and the command line's. Either may
// have started the daemon. These say which runs, which is older, and what is holding
// back a restart, in words. No Electron here: the main process answers.

const POLL_MS = 30_000

export function useDaemonStatus(poll = false): [DaemonStatus | undefined, () => void] {
  const bridge = window.omni?.daemon
  const [status, setStatus] = useState<DaemonStatus>()
  const load = useCallback(() => {
    void bridge?.status?.().then(setStatus, () => {})
  }, [bridge])
  useEffect(() => {
    load()
    if (!poll) return
    const t = setInterval(load, POLL_MS)
    return () => clearInterval(t)
  }, [load, poll])
  return [status, load]
}

const startedBy = (ours: boolean | undefined) => (ours === true ? ', started by this app' : ours === false ? ', started outside this app' : '')

// versionWords is the two versions, and what follows from them.
export function versionWords(s: DaemonStatus): { versions: string; standing: string; offer?: 'restart' | 'update' } {
  const d = s.daemon
  if (!d) return { versions: `This app is omni ${s.app}. Nothing is running in the background.`, standing: 'omni starts one when it needs it.' }
  const versions = `This app is omni ${s.app}. The background helper is omni ${d.version}${startedBy(d.ours)}.`
  const o = s.outcome
  switch (d.order) {
    case 'same':
      return { versions, standing: 'They match.' }
    case 'newer':
      return { versions, standing: 'The background helper is newer, so omni leaves it running. Update this app to match it.', offer: 'update' }
    case 'unknown':
      return { versions, standing: 'omni can’t tell which is newer, so it leaves the background helper as it is.', offer: s.bundled ? 'restart' : undefined }
    case 'older':
      if (o?.kind === 'waiting') return { versions, standing: `The background helper is older. It restarts with this app’s version once this is done: ${o.busy.join('; ')}.` }
      if (!s.bundled) return { versions, standing: 'The background helper is older. Restart it from a newer omni with `omni daemon restart`.' }
      return { versions, standing: 'The background helper is older. Restarting it with this app’s copy keeps your sessions.', offer: 'restart' }
  }
}

// DaemonVersions is the block in Settings.
export function DaemonVersions() {
  const bridge = window.omni?.daemon
  const [status, reload] = useDaemonStatus()
  const [working, setWorking] = useState(false)
  const [problem, setProblem] = useState<string>()
  if (!status) return null
  const w = versionWords(status)
  const restart = () => {
    setWorking(true)
    setProblem(undefined)
    void (bridge?.restart?.() ?? Promise.resolve({ problem: 'This window can’t restart the background helper.' }))
      .then(
        (r) => setProblem(r.problem),
        (e: unknown) => setProblem(e instanceof Error ? e.message : String(e)),
      )
      .finally(() => {
        setWorking(false)
        reload()
      })
  }
  return (
    <div className="set-versions">
      <p>{w.versions}</p>
      <p>{w.standing}</p>
      {problem && <p role="status">{problem}</p>}
      {w.offer === 'restart' && (
        <button className="btn" disabled={working} onClick={restart}>
          {working ? 'Restarting…' : 'Restart the background helper'}
        </button>
      )}
      {w.offer === 'update' && (
        <button className="btn" onClick={() => void bridge?.checkUpdates?.()}>
          Check for Updates
        </button>
      )}
    </div>
  )
}

// RestartWait is the note while an update waits to restart the daemon, so the wait is
// on screen and not only in a log.
export function RestartWait() {
  const [status] = useDaemonStatus(true)
  const o = status?.outcome
  if (!status || o?.kind !== 'waiting') return null
  return (
    <aside className="restart-wait" role="status" aria-label="Background helper update waiting">
      <strong>omni {status.app} is installed, and the background helper is still {o.from}</strong>
      <p>It restarts once this is done, and your sessions come back: {o.busy.join('; ')}.</p>
    </aside>
  )
}
