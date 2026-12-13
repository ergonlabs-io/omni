import { useState } from 'react'
import { Spinner } from './Icon'
import { describeStop, FORCE_STOP_WARNING, type StopOutcome } from './stopOutcome'

type Props = {
  run: () => Promise<StopOutcome>
  offline?: boolean
  onClose: () => void
  preview?: 'confirm' | 'working' | StopOutcome | 'failed'
}

// ForceStop asks once, says what it will do, does it, and shows what happened. It stays
// until the person dismisses the outcome, so a stop is never silent.
export function ForceStop({ run, offline, onClose, preview }: Props) {
  const [phase, setPhase] = useState<'confirm' | 'working' | 'failed' | StopOutcome>(preview ?? 'confirm')
  const [why, setWhy] = useState<string>()
  const go = () => {
    setPhase('working')
    run().then(setPhase, (e: unknown) => {
      setWhy(e instanceof Error ? e.message : String(e))
      setPhase('failed')
    })
  }
  if (phase === 'confirm') {
    return (
      <div className="box resume force" role="alertdialog" aria-label="Force stop" aria-describedby="force-why">
        <span id="force-why">{FORCE_STOP_WARNING}</span>
        <span className="box-choice">
          <button className="btn ghost" autoFocus onClick={onClose}>
            Cancel
          </button>
          <button className="btn danger" disabled={offline} onClick={go}>
            Force stop
          </button>
        </span>
      </div>
    )
  }
  if (phase === 'working') {
    return (
      <div className="box resume force" role="status">
        <span className="force-working">
          <Spinner /> Stopping…
        </span>
      </div>
    )
  }
  if (phase === 'failed') {
    return (
      <div className="box resume force" role="alert">
        <span>Force stop didn’t go through{why ? `: ${why}` : '.'} The turn may still be running.</span>
        <span className="box-choice">
          <button className="btn ghost" onClick={onClose}>
            Close
          </button>
          <button className="btn danger" disabled={offline} onClick={go}>
            Try again
          </button>
        </span>
      </div>
    )
  }
  return (
    <div className="box resume force" role="status" aria-label="Force stop result">
      <span>{describeStop(phase).join(' ')}</span>
      <button className="btn" autoFocus onClick={onClose}>
        Done
      </button>
    </div>
  )
}
