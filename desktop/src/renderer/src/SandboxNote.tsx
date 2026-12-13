import { useState } from 'react'
import { isKind, type LogState } from '@ergonlabs/omni-client'
import { Icon } from './Icon'
import { stopped } from './toolDetail'

// The code of the notes a launch puts first in a wrapped session's log, saying how far
// omni's limits reach into an agent that runs its own. They're for whoever wants to check,
// so the transcript says one line and keeps the notes behind it. The log has all of them.
export const SANDBOX_NOTE = 'sandbox_chosen'

const AGENTS: Record<string, string> = { 'wrapped:claude': 'Claude Code', 'wrapped:codex': 'Codex' }

export const onMac = (): boolean => typeof navigator !== 'undefined' && navigator.userAgent.includes('Mac')

// What a note says about another system is left out of what a Mac shows.
export const noteText = (text: string, mac: boolean): string => stopped(mac ? text.replace(/;\s*on Linux [^.]*(?=\.|$)/g, '') : text)

// SandboxNote stands where the first of them is, and the others draw nothing.
export function SandboxNote({ id, log, kind, mac = onMac(), open: start = false }: { id: string; log: LogState; kind?: string; mac?: boolean; open?: boolean }) {
  const [open, setOpen] = useState(start)
  const notes = log.rows.flatMap((r) => (isKind(r.item, 'notice') && r.item.code === SANDBOX_NOTE ? [r.item] : []))
  if (notes[0]?.id !== id) return null
  const agent = AGENTS[kind ?? '']
  return (
    <div className="sandbox-note">
      <div className="line">
        <Icon name="info" size={14} />
        <span>
          Runs under {agent ? `${agent}’s` : 'the agent’s'} own permissions; omni can’t fully contain it.{' '}
          <button className="link" aria-expanded={open} onClick={() => setOpen(!open)}>
            Details
          </button>
        </span>
      </div>
      {open && (
        <div className="tool-out">
          {notes.map((n) => (
            <p key={n.id} className="tool-note">
              {noteText(n.text, mac)}
            </p>
          ))}
        </div>
      )}
    </div>
  )
}
