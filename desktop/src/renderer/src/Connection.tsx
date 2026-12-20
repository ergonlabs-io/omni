import { useState } from 'react'
import type { DaemonStatus } from '../../main/refresh'
import { Icon, Spinner } from './Icon'

export type ConnectionState = {
  id: string
  title: string
  body: string
  action?: string
  act?: 'retry' | 'restart' | 'update' // what the action does; retry when unset
  note?: string // what came of the last press, in a sentence
  working?: boolean // the action is under way
  detail?: string // the daemon's own words, as text
  blocks?: boolean // nothing can work, so it takes the whole window
  log?: boolean // the background service's log may say why
}

export const connectionStates: ConnectionState[] = [
  { id: 'connecting', title: 'Connecting to omni', body: 'Your sessions keep running in the background, so they’re unaffected.' },
  {
    id: 'unreachable',
    title: 'Can’t reach omni',
    body: 'It isn’t answering. omni will keep trying.',
    action: 'Try now',
    log: true,
  },
  {
    id: 'mismatch',
    title: 'The background helper is older than this app',
    body: 'The background helper running now is omni 0.3.0, and speaks protocol 0. This app is 0.4.0, and speaks protocol 1. Restart the background helper with this app’s copy: your sessions are kept and come back. It was started outside this app, probably by omni’s command line. omni keeps trying, and connects once they match.',
    action: 'Restart the background helper',
    act: 'restart',
    detail: 'omni-desktop 0.4.0 speaks protocol 1, newer than this daemon (omni 0.3.0) serves (0): update omni',
    blocks: true,
  },
  {
    id: 'damaged',
    title: 'This copy of omni is damaged',
    body: 'Part of omni is missing or won’t run. Move omni to the Trash and install it again. Your sessions aren’t stored in the app.',
    action: 'Try again',
    blocks: true,
  },
  {
    id: 'diskimage',
    title: 'omni is running from the disk image',
    body: 'omni would stop when you eject the disk image, and take your sessions with it, so it won’t start from here. Move omni to Applications and open it from there, or drag omni into the Applications folder in the Finder window, eject the disk image, and open omni from Applications.',
    action: 'Move to Applications',
    blocks: true,
  },
  {
    id: 'stuck',
    title: 'omni is running, but it isn’t answering',
    body: 'It may be one you started, so this app won’t touch it. Stop that process, and omni will pick up from there.',
    action: 'Try again',
    detail: 'error: daemon already running (pid 4242)',
    blocks: true,
    log: true,
  },
  {
    id: 'failed',
    title: 'omni couldn’t start',
    body: 'Your sessions are safe. This is what it said.',
    action: 'Try again',
    detail: 'error: daemon: /Users/v/.omni/run/daemon.sock exists and is not a socket; move it out of the way',
    blocks: true,
    log: true,
  },
  {
    id: 'reconnecting',
    title: 'Reconnecting…',
    body: 'The connection to omni dropped, and omni keeps trying. Once it’s back, open any session that was waiting for you: if its question was stopped, the session says so and you can continue.',
  },
]

export function Connection({ state, onAction, onShowLog }: { state: ConnectionState; onAction?: () => void; onShowLog?: () => Promise<string | undefined> }) {
  const [problem, setProblem] = useState<string>() // why the log couldn't be shown
  const showLog = () => void onShowLog?.().then(setProblem, () => setProblem('The log couldn’t be shown.'))
  // Connecting usually takes no time at all, so it fades in late rather than flashing.
  const waiting = !state.action && !state.blocks
  return (
    <div className={waiting ? 'connection late' : 'connection'}>
      <span className="connection-mark">{waiting ? <Spinner size={20} /> : <Icon name={state.blocks ? 'alert' : 'plug'} size={20} />}</span>
      <h3>{state.title}</h3>
      <p>{state.body}</p>
      {state.note && <p role="status">{state.note}</p>}
      {state.detail && <pre className="connection-detail">{state.detail}</pre>}
      {problem && <p role="status">{problem}</p>}
      {(state.action || (state.log && onShowLog)) && (
        <div className="connection-actions">
          {state.action && (
            <button className="btn" onClick={onAction} disabled={state.working}>
              {state.working ? 'Working…' : state.action}
            </button>
          )}
          {state.log && onShowLog && (
            <button className="btn ghost" onClick={showLog}>
              Show log
            </button>
          )}
        </div>
      )}
    </div>
  )
}

// What a daemon says when it won't speak this app's protocol (data on version_mismatch).
export type Refusal = { message: string; update?: string; range?: { oldest: number; newest: number } }

const protocols = (r: { oldest: number; newest: number }) => (r.oldest === r.newest ? `protocol ${r.newest}` : `protocols ${r.oldest} to ${r.newest}`)
const KEEPS_TRYING = 'omni keeps trying, and connects once they match.'

// mismatchState is the screen for a protocol mismatch: both versions, which side is
// older, and the way out. The daemon's answer says which side to update; the status,
// from the main process, says what the daemon is and whether this app can restart it.
export function mismatchState(refusal: Refusal, status: DaemonStatus | undefined, speaks: number): ConnectionState {
  const d = status?.daemon
  const daemon = d ? `omni ${d.version}` : 'omni'
  const daemonSpeaks = refusal.range ? `, and speaks ${protocols(refusal.range)}` : ''
  const app = status ? `This app is ${status.app}, and speaks protocol ${speaks}.` : `This app speaks protocol ${speaks}.`
  const base = { id: 'mismatch', detail: refusal.message, blocks: true }
  const waiting = status?.outcome?.kind === 'waiting' ? ` A restart is waiting until this is done: ${status.outcome.busy.join('; ')}.` : ''

  if (refusal.update === 'client') {
    return {
      ...base,
      title: 'This app is older than the background helper',
      body: `The background helper running now is ${daemon}${daemonSpeaks}. ${app} Update this app. ${KEEPS_TRYING}`,
      action: 'Check for Updates',
      act: 'update',
    }
  }
  if (refusal.update === 'daemon') {
    const outside = d?.ours === false ? ' It was started outside this app, probably by omni’s command line.' : ''
    // A newer daemon is never replaced, and a build from source has no daemon to start.
    if (status?.bundled && d?.order !== 'newer') {
      return {
        ...base,
        title: 'The background helper is older than this app',
        body: `The background helper running now is ${daemon}${daemonSpeaks}. ${app} Restart the background helper with this app’s copy: your sessions are kept and come back.${outside}${waiting} ${KEEPS_TRYING}`,
        action: 'Restart the background helper',
        act: 'restart',
      }
    }
    return {
      ...base,
      title: 'The background helper is older than this app',
      body: `The background helper running now is ${daemon}${daemonSpeaks}. ${app} Update omni’s command line, then run \`omni daemon restart\`. ${KEEPS_TRYING}`,
      action: 'Try now',
    }
  }
  return {
    ...base,
    title: 'This app and the background helper don’t match',
    body: `The background helper running now is ${daemon}${daemonSpeaks}. ${app} Update whichever is older. ${KEEPS_TRYING}`,
    action: 'Try now',
  }
}
