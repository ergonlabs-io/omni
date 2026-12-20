import { type MouseEvent, useMemo, useState } from 'react'
import { formatCommand, type LogState, type Row } from '@ergonlabs/omni-client'
import { CommandLines } from './Marked'
import { Icon } from './Icon'
import { authorityOf, isWaiting, type PeerItem, questionOf, readBody, type Sender, senderName, typeWord, waitingWords } from './peerMessage'

type Props = {
  item: PeerItem
  row: Row
  log: LogState
  sender?: Sender
  state: string // the session's, for what a waiting message is waiting on
}

const SHOWN_LINES = 24
const SHOWN_CHARS = 4000

// PeerCard is what another session said (§9 of docs/design.md). Its own border and header
// keep it from reading as you or as omni. The header is the daemon's word, and nothing
// the sender wrote gets there. The body is text, and only the app draws anything in it.
export function PeerCard({ item, row, log, sender, state }: Props) {
  const body = useMemo(() => readBody(item.body), [item.body])
  const authority = authorityOf(item.authority)
  const gone = sender?.state === 'gone'
  return (
    <article className="peer" data-item={item.id} aria-label={`${typeWord(item.type)} from ${senderName(sender, item.from)}`}>
      <header className="peer-head">
        <Icon name="session" size={14} />
        <span className="peer-type">{typeWord(item.type)}</span>
        <span className="peer-from" title={item.from}>
          from <span className={gone ? undefined : 'peer-name'}>{senderName(sender, item.from)}</span>
        </span>
        <span className="tag" title={authority.why}>
          {authority.word}
        </span>
        {item.urgent && <span className="tag">Urgent</span>}
        {item.senderTainted && (
          <span className="tag taint" title="The sender had read something omni doesn’t trust before it wrote this, so this session now counts as having read some too.">
            <Icon name="shieldOff" size={12} />
            Sender read untrusted content
          </span>
        )}
      </header>
      {body.replyTo && <Question id={body.replyTo} log={log} />}
      <PeerText text={body.text} />
      {isWaiting(row, log) && (
        <div className="peer-wait" role="note">
          <Icon name="info" size={14} />
          <span>{waitingWords(state)}</span>
        </div>
      )}
    </article>
  )
}

function Question({ id, log }: { id: string; log: LogState }) {
  const question = useMemo(() => questionOf(id, log), [id, log])
  if (!question) return <div className="peer-reply still">Answers a question that isn’t loaded here</div>
  const show = (e: MouseEvent<HTMLElement>) => {
    const target = e.currentTarget.closest('.log')?.querySelector(`[data-item="${CSS.escape(question.itemId)}"]`)
    target?.scrollIntoView({ block: 'center' })
    target?.animate([{ backgroundColor: 'var(--selected)' }, { backgroundColor: 'transparent' }], { duration: 1200 })
  }
  return (
    <button className="peer-reply" title="Go to the question" onClick={show}>
      <Icon name="arrowUp" size={12} />
      <span>Answers</span>
      <span className="t">{question.text || 'the question above'}</span>
    </button>
  )
}

function PeerText({ text }: { text: string }) {
  const [all, setAll] = useState(false)
  const long = text.length > SHOWN_CHARS
  const { lines, lineCount } = useMemo(() => formatCommand(all ? text : text.slice(0, SHOWN_CHARS)), [text, all])
  const cut = !all && (long || lines.length > SHOWN_LINES)
  return (
    <div className="peer-body">
      <CommandLines lines={cut ? lines.slice(0, SHOWN_LINES) : lines} />
      {cut && (
        <button className="link" onClick={() => setAll(true)}>
          Show all {long ? 'of it' : `${lineCount} lines`}
        </button>
      )}
    </div>
  )
}
