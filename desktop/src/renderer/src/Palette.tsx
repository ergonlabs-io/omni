import { Fragment, useEffect, useMemo, useRef, useState } from 'react'
import { relative, type SearchHit, type SearchSessionsResult, sessionLabel, stateOf } from '@ergonlabs/omni-client'
import { searchWords, type Target } from './found'
import { FAILED, Icon, StateMark } from './Icon'
import type { SessionListItem } from './Sidebar'
import { useDialog } from './useDialog'

export type Command = { id: string; label: string; keys?: string; run: () => void }

type Hit = { id: string; group: string; label: string; hint?: string | undefined; keys?: string | undefined; item?: SessionListItem | undefined; said?: SearchHit; run: () => void }

// Search is the daemon's session.search: what was said or done, not only names.
// stop ends the one still being looked for, if any.
export type Search = ((query: string) => Promise<SearchSessionsResult>) & { stop?: () => void }

type SearchCall = (params: { query: string; cancel?: boolean }) => Promise<SearchSessionsResult>

export function searchOf(call: SearchCall): Search {
  let out = 0
  return Object.assign((query: string) => {
    out++
    return call({ query }).finally(() => out--)
  }, {
    stop: () => {
      // A failure means there is nothing left to end.
      if (out > 0) void call({ query: '', cancel: true }).catch(() => {})
    },
  })
}

type Answer = { query: string; result?: SearchSessionsResult; error?: string }

const WAIT = 250 // ms after the last key, so a word being typed is searched once

// useSaid asks the daemon for the sessions that hold the words, once they settle. An
// answer is shown only for the words it was asked about.
function useSaid(search: Search | undefined, text: string): { answer: Answer | undefined; waiting: boolean } {
  const [answer, setAnswer] = useState<Answer>()
  const ask = useRef(search)
  ask.current = search
  const query = text.trim()
  const wanted = !!search && searchWords(query).length > 0
  // Nobody is left to read the answer once the palette has closed.
  useEffect(() => () => ask.current?.stop?.(), [])
  useEffect(() => {
    if (!wanted) return ask.current?.stop?.()
    let current = true
    const timer = setTimeout(() => {
      ask.current?.(query).then(
        (result) => current && setAnswer({ query, result }),
        (e: unknown) => current && setAnswer({ query, error: e instanceof Error ? e.message : String(e) }),
      )
    }, WAIT)
    return () => {
      current = false
      clearTimeout(timer)
    }
  }, [query, wanted])
  const shown = wanted && answer?.query === query ? answer : undefined
  return { answer: shown, waiting: wanted && !shown }
}

// allUnlisted says something matched, and none of it in a session this app lists,
// so none of it is shown.
export const allUnlisted = (answered: SearchHit[], sessions: SessionListItem[]): boolean =>
  answered.length > 0 && !answered.some((h) => sessions.some((s) => s.id === h.session.id))

// Marked is a line with the words searched for picked out. It is text from a
// session, so it is only ever drawn as text.
export function Marked({ text, words }: { text: string; words: string[] }) {
  if (words.length === 0) return <>{text}</>
  const any = new RegExp(`(${words.map((w) => w.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('|')})`, 'giu')
  return <>{text.split(any).map((part, i) => (i % 2 ? <mark key={i}>{part}</mark> : part))}</>
}

type Props = {
  sessions: SessionListItem[]
  commands: Command[]
  onOpen: (id: string, at?: Target) => void
  onClose: () => void
  search?: Search | undefined // absent while the daemon can't be asked
  preview?: boolean // in the gallery, where taking focus would scroll the page
}

// paletteHits is the list: sessions by name, actions, then what the daemon found
// was said or done. That goes last, so that an answer arriving moves nothing
// already there.
export function paletteHits(words: string[], sessions: SessionListItem[], commands: Command[], answered: SearchHit[], onOpen: Props['onOpen']): Hit[] {
  const hits = (s: string) => words.every((w) => s.toLowerCase().includes(w))
  const named = sessions.filter((s) => hits(`${sessionLabel(s.session)} ${s.project}`))
  // A session this app doesn't list, such as one deleted since, can't be opened.
  // One found by its name alone is already listed above.
  const listed = new Set(sessions.map((s) => s.id))
  const said = answered.filter((h) => listed.has(h.session.id) && (h.line || !named.some((s) => s.id === h.session.id)))
  return [
    ...named.map((s) => ({ id: s.id, group: 'Sessions', label: sessionLabel(s.session), hint: s.project, item: s, run: () => onOpen(s.id) })),
    ...commands.filter((c) => hits(c.label)).map((c) => ({ id: c.id, group: 'Actions', label: c.label, keys: c.keys, run: c.run })),
    ...said.map((h) => {
      const item = sessions.find((s) => s.id === h.session.id)
      const at = h.itemId ? { itemId: h.itemId, seq: h.seq ?? undefined } : undefined
      return { id: `said:${h.session.id}`, group: 'Said or done', label: sessionLabel(h.session), hint: item?.project, item, said: h, run: () => onOpen(h.session.id, at) }
    }),
  ]
}

// Palette searches session names and what was said in them, and runs actions. There is no
// approve here and there never should be: a decision needs the full subject (§5).
export function Palette({ sessions, commands, onOpen, onClose, search, preview }: Props) {
  const [text, setText] = useState('')
  const [at, setAt] = useState(0)
  const list = useRef<HTMLDivElement>(null)
  const dialog = useRef<HTMLDivElement>(null)
  useDialog(dialog, onClose, preview)
  const { answer, waiting } = useSaid(search, text)
  const words = useMemo(() => text.toLowerCase().split(/\s+/).filter(Boolean), [text])

  const found = useMemo(() => paletteHits(words, sessions, commands, answer?.result?.hits ?? [], onOpen), [words, sessions, commands, onOpen, answer])

  const unlisted = allUnlisted(answer?.result?.hits ?? [], sessions)

  const pick = (i: number) => {
    const hit = found[i]
    if (!hit) return
    onClose()
    hit.run()
  }
  const move = (to: number) => {
    const next = Math.max(0, Math.min(found.length - 1, to))
    setAt(next)
    list.current?.querySelectorAll('[role="option"]')[next]?.scrollIntoView({ block: 'nearest' })
  }

  return (
    <div className="scrim" onMouseDown={onClose}>
      <div ref={dialog} className="palette" role="dialog" aria-modal="true" aria-label="Command palette" tabIndex={-1} onMouseDown={(e) => e.stopPropagation()}>
        <div className="palette-input">
          <Icon name="search" size={16} />
          <input
            autoFocus={!preview}
            aria-label="Search sessions and actions"
            placeholder={search ? 'Search names, what was said, or actions' : 'Search sessions and actions'}
            value={text}
            onChange={(e) => {
              setText(e.target.value)
              setAt(0)
            }}
            onKeyDown={(e) => {
              if (e.key === 'ArrowDown') move(at + 1)
              else if (e.key === 'ArrowUp') move(at - 1)
              else if (e.key === 'Enter' && !e.nativeEvent.isComposing) pick(at)
              else return
              e.preventDefault()
              e.stopPropagation()
            }}
          />
        </div>
        <div ref={list} className="palette-list" role="listbox" aria-label="Results">
          {found.map((hit, i) => (
            <Fragment key={hit.id}>
              {hit.group !== found[i - 1]?.group && <div className="palette-group">{hit.group}</div>}
              <button
                role="option"
                aria-selected={i === at}
                className={`hit${hit.said ? ' said' : ''}${i === at ? ' on' : ''}`}
                onMouseMove={() => setAt(i)}
                onClick={() => pick(i)}
              >
                <span className="hit-head">
                  {hit.item && <StateMark state={hit.item.failed ? FAILED : stateOf(hit.item.session)} />}
                  <span className="row-name">{hit.label}</span>
                  {hit.hint && <span className="hint">{hit.hint}</span>}
                  {hit.said && (
                    <span className="hint" title={new Date(hit.said.atMs).toLocaleString()}>
                      {relative(hit.said.atMs)}
                    </span>
                  )}
                  {hit.keys && <kbd>{hit.keys}</kbd>}
                </span>
                {hit.said?.line && (
                  <span className="hit-lines">
                    {hit.said.before && <span>{hit.said.before}</span>}
                    <span className="hit-line">
                      <Marked text={hit.said.line} words={searchWords(text)} />
                    </span>
                    {hit.said.after && <span>{hit.said.after}</span>}
                  </span>
                )}
              </button>
            </Fragment>
          ))}
          {waiting && <p className="empty">Searching what was said…</p>}
          {answer?.error && <p className="empty">Couldn’t search what was said: {answer.error}</p>}
          {answer?.result?.partial && <p className="empty">The search took too long to read every session, so some matches may be missing.</p>}
          {answer?.result?.more && <p className="empty">There may be older matches. Add a word to narrow it.</p>}
          {!!answer?.result?.unread && <p className="empty">{answer.result.unread === 1 ? '1 session' : `${answer.result.unread} sessions`} couldn’t be read, so wasn’t searched.</p>}
          {unlisted && <p className="empty">What matched is in sessions that aren’t listed here.</p>}
          {found.length === 0 && !waiting && !answer?.error && !unlisted && <p className="empty">Nothing matches.</p>}
        </div>
      </div>
    </div>
  )
}

const KEYS: [string, string][] = [
  ['⌘K', 'Search sessions and actions'],
  ['⌘N', 'New session'],
  ['⌘1…9', 'Jump to an item in Needs you'],
  ['⌘.', 'Stop'],
  ['⌘\\', 'Show or hide details'],
  ['⌘B', 'Show or hide the sidebar'],
  ['⌘,', 'Settings'],
  ['Esc', 'Stop, from the message box'],
  ['↑', 'Recall your last message'],
  ['PgUp / PgDn', 'Scroll the transcript, from the message box'],
  ['⌘⇧D', 'Open Changes'],
  ['⌘⇧B', 'Show or hide the browser'],
  ['J / K', 'Next or previous file in Changes'],
  ['Esc', 'Close a window or the diff'],
  ['?', 'This list'],
]

export function Shortcuts({ onClose }: { onClose: () => void }) {
  const dialog = useRef<HTMLDivElement>(null)
  useDialog(dialog, onClose)

  return (
    <div className="scrim" onMouseDown={onClose}>
      <div ref={dialog} className="sheet" role="dialog" aria-modal="true" aria-label="Keyboard shortcuts" tabIndex={-1} onMouseDown={(e) => e.stopPropagation()}>
        <h3>Keyboard shortcuts</h3>
        <dl className="keys">
          {KEYS.map(([key, what]) => (
            <div key={what}>
              <dt>
                <kbd>{key}</kbd>
              </dt>
              <dd>{what}</dd>
            </div>
          ))}
        </dl>
        <p className="sheet-note">No key approves anything. A decision needs you to read what it’s for.</p>
      </div>
    </div>
  )
}
