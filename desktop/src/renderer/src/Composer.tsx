import { useEffect, useRef, useState, type Ref } from 'react'
import { newMsgId, sessionLabel, type Session } from '@ergonlabs/omni-client'
import { Chips } from './Chips'
import { Icon, Spinner } from './Icon'
import type { Actions } from './SessionView'
import { type Attachments, limitsText } from './useAttachments'
import { load, save } from './useView'
import { STUCK_AFTER_MS } from './stopOutcome'

type Props = {
  ref: Ref<HTMLTextAreaElement>
  session: Session
  refill?: string
  actions: Actions
  attachments: Attachments
  offline?: boolean
  lastSent?: string // what Up recalls, so a correction after Stop is one key
  onPage?: (direction: 1 | -1) => void // reading back without leaving the box
  onForceStop?: () => void // offered when Stop has been pending a while
  stopping?: boolean // a stop was asked for and the turn is still open
  stuckAlready?: boolean // for the gallery, which won't wait to show it
}

const draftKey = (id: string) => `omni.draft.${id}`

// It names the session, so you can tell where you're typing, but a whole sentence of
// title would wrap and make the box jump when you start.
function placeholder(session: Session): string {
  const label = sessionLabel(session)
  return label.length > 48 ? 'Message this session…' : `Message ${label}…`
}

// A session the daemon won't take a message for won't take a stop either, and a turn
// has to be open to have anything to stop.
export const canStop = (session: Session) => (session.state === 'running' || session.state === 'requires_action') && !session.inputRefused

export function Composer({ ref, session, refill, actions, attachments, offline, lastSent, onPage, onForceStop, stopping = false, stuckAlready = false }: Props) {
  const [draft, setDraftState] = useState(() => load(draftKey(session.id), ''))
  const [sending, setSending] = useState(false)
  const [confirming, setConfirming] = useState(false)
  // One id per message, kept through a failure, so sending again can't send twice.
  const msgId = useRef<string>(undefined)
  const open = canStop(session)
  const picker = useRef<HTMLInputElement>(null)
  // A refused file stays until it's taken off, so nothing goes without what it looks
  // like it's going with.
  const waiting = attachments.busy || attachments.refused
  const canSend = (draft.trim() || attachments.ids.length > 0) && !waiting && !sending && !offline

  const setDraft = (text: string) => {
    setDraftState(text)
    save(draftKey(session.id), text || undefined)
  }
  useEffect(() => {
    if (refill !== undefined) setDraft(refill)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [refill])
  // A stop the turn hasn't answered for a while is a stuck turn: say so, and offer the
  // stop that doesn't depend on the model.
  const [stuck, setStuck] = useState(stuckAlready)
  useEffect(() => {
    if (!stopping || !open) {
      setStuck(false)
      return
    }
    const t = setTimeout(() => setStuck(true), STUCK_AFTER_MS)
    return () => clearTimeout(t)
  }, [stopping, open])

  const send = async () => {
    const text = draft.trim()
    if (!canSend) return
    msgId.current ??= newMsgId()
    setSending(true)
    try {
      await actions.send(text, msgId.current, attachments.ids)
      msgId.current = undefined
      setDraft('')
      attachments.clear()
    } catch {
      // The draft stays, and the session view shows why.
    } finally {
      setSending(false)
    }
  }
  // The session view shows why one was refused.
  const stop = () => void actions.stop().catch(() => {})

  if (session.state === 'ended') {
    return (
      <div className="box resume">
        <span>This session has ended.</span>
        <button className="btn" disabled={offline} onClick={() => void actions.resume().catch(() => {})}>
          Resume
        </button>
      </div>
    )
  }
  if (session.stuckWriter) {
    const { pid } = session.stuckWriter
    // It kills something in someone's terminal, so it asks once, by name (§4.6 of docs/design.md).
    if (confirming) {
      return (
        <div className="box resume" role="alertdialog" aria-label="Force stop">
          <span>Kill process {pid}? The agent stops in its terminal, even if someone is using it there.</span>
          <span className="box-choice">
            <button className="btn ghost" autoFocus onClick={() => setConfirming(false)}>
              Cancel
            </button>
            <button className="btn danger" disabled={offline} onClick={() => void actions.forceStop(pid).catch(() => setConfirming(false))}>
              Kill process {pid}
            </button>
          </span>
        </div>
      )
    }
    return (
      <div className="box resume">
        <span>The process writing this session has stopped answering (pid {pid}). Force stop kills the agent in its terminal.</span>
        <button className="btn danger" disabled={offline} onClick={() => setConfirming(true)}>
          Force stop
        </button>
      </div>
    )
  }
  // The daemon's word, not a guess from the session's kind: it refuses the same message
  // with the same reason, so nothing here can look sent and go nowhere.
  if (session.inputRefused) {
    return (
      <div className="box resume">
        <span>{session.inputRefused}</span>
      </div>
    )
  }
  return (
    <div className="box attach">
      <Chips attachments={attachments} />
      {stuck && onForceStop && (
        <div className="stuck-turn" role="status">
          <span>This turn hasn’t stopped. Force stop ends it without asking the model.</span>
          <button className="btn danger small" disabled={offline} onClick={onForceStop}>
            Force stop…
          </button>
        </div>
      )}
      <div className="box-row">
        <button className="round" disabled={offline} aria-label="Attach files" title={limitsText(attachments.limits)} onClick={() => picker.current?.click()}>
          <Icon name="plus" size={15} />
        </button>
        <input
          ref={picker}
          type="file"
          multiple
          hidden
          aria-hidden
          onChange={(e) => {
            if (e.target.files) attachments.add(e.target.files)
            e.target.value = '' // so the same file can be picked again
          }}
        />
        <textarea
          ref={ref}
          rows={1}
          value={draft}
          onChange={(e) => setDraft(e.target.value)}
          onPaste={(e) => {
            if (e.clipboardData.files.length === 0) return
            e.preventDefault()
            attachments.add(e.clipboardData.files)
          }}
          onKeyDown={(e) => {
            // Enter during IME composition picks a candidate. It must never send.
            if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
              e.preventDefault()
              void send()
            } else if (e.key === 'ArrowUp' && !draft && lastSent) {
              e.preventDefault()
              setDraft(lastSent)
            } else if (e.key === 'Escape' && open && !offline) {
              stop()
            } else if ((e.key === 'PageUp' || e.key === 'PageDown') && onPage) {
              e.preventDefault()
              onPage(e.key === 'PageUp' ? -1 : 1)
            }
          }}
          placeholder={placeholder(session)}
          aria-label="Message"
        />
        <div className="box-acts">
          {open && (
            <button className="round" disabled={offline || stopping} aria-label={stopping ? 'Stopping…' : 'Stop'} title="Stop  ⌘." onClick={stop}>
              {stopping ? <Spinner /> : <Icon name="stop" size={14} />}
              <span className="sr-only">{stopping ? 'Stopping…' : 'Stop'}</span>
            </button>
          )}
          <button className="round solid" disabled={!canSend} aria-label="Send" title="Send  ↩" onClick={() => void send()}>
            <Icon name="arrowUp" size={15} />
            <span className="sr-only">Send</span>
          </button>
        </div>
      </div>
    </div>
  )
}
