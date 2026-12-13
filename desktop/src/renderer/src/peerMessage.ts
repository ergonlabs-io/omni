// What a peer_message says, in words a person reads. The sender, type and authority are
// the daemon's. Everything else in the body is the sender's, and only ever text.
import { isKind, type Item, type LogState, type Row, RpcError, type Session } from '@ergonlabs/omni-client'
import { record } from './toolDetail'

export type PeerItem = Extract<Item, { kind: 'peer_message' }>
type ToolItem = Extract<Item, { kind: 'tool_call' }>

export type Sender = { state: 'found'; name: string } | { state: 'gone' } | { state: 'unknown' }
export type Senders = ReadonlyMap<string, Sender>

const text = (value: unknown): string => (typeof value === 'string' ? value : '')

export type PeerBody = { id?: string; replyTo?: string; text: string }

// readBody reads the envelope. One that can't be read is still shown, as the text it is.
export function readBody(body: unknown): PeerBody {
  const envelope = record(body)
  const parts = Array.isArray(envelope?.parts) ? envelope.parts : []
  if (parts.length === 0) return { text: typeof body === 'string' ? body : (JSON.stringify(body) ?? '') }
  const meta = record(envelope?.metadata)
  const refs = Array.isArray(meta?.refs) ? meta.refs.map(text).filter(Boolean).join(', ') : ''
  const words = parts.map((p) => text(record(p)?.text)).filter(Boolean).join('\n')
  const lines = [['topic', text(meta?.topic)], ['status', text(meta?.status)], ['refs', refs]].flatMap(([name, value]) => (value ? [`${name}: ${value}`] : []))
  return {
    id: text(envelope?.messageId) || undefined,
    replyTo: text(meta?.replyTo) || undefined,
    text: [...lines, ...(words ? [words] : [])].join('\n'),
  }
}

const TYPES: Record<string, string> = {
  chat: 'Message',
  ask: 'Question',
  answer: 'Answer',
  share: 'Shared',
  subscribe: 'Subscription',
  notify: 'Update',
  'review.request': 'Review request',
  'review.comment': 'Review comment',
  result: 'Result',
}
export const typeWord = (type: string): string => TYPES[type] ?? type

const AUTHORITIES: Record<string, { word: string; why: string }> = {
  parent: { word: 'Parent session', why: 'The daemon says this session started this one. It can change this session’s task, and gives it no more access.' },
  child: { word: 'Child session', why: 'The daemon says this session was started by this one.' },
  session: { word: 'Other session', why: 'The daemon says this is another session on this device, which has no authority here.' },
}
export const authorityOf = (authority: string): { word: string; why?: string } => AUTHORITIES[authority] ?? { word: authority }

export function senderName(sender: Sender | undefined, id: string): string {
  if (sender?.state === 'found') return sender.name
  return sender?.state === 'gone' ? 'a session that’s gone' : id
}

// resolveSender asks the daemon who sent a message. Undefined means it didn't say, such
// as over a dropped connection, so nothing is claimed about the sender.
export async function resolveSender(resolve: (address: string) => Promise<Session>, id: string): Promise<Sender | undefined> {
  try {
    const session = await resolve(id)
    return { state: 'found', name: session.address || session.name || id }
  } catch (e) {
    if (e instanceof RpcError && e.code === 'gone') return { state: 'gone' }
    if (e instanceof RpcError && e.code === 'not_found') return { state: 'unknown' }
    return undefined
  }
}

const delivery = (id: string): string => `delivered:${id}`

// isDelivery is the copy of a message that went to the model, wrapped in what the model
// has to be told. The card already shows the message, so the copy only shows in Verbose.
export function isDelivery(item: Item, log: LogState): boolean {
  if (!isKind(item, 'user_message') || item.source !== 'peer' || !item.id.startsWith('delivered:')) return false
  return log.index.has(item.id.slice('delivered:'.length))
}

// isWaiting follows the daemon's inbox: a message with no delivery hasn't reached a
// model. A fork keeps its source's log, and its source still has the messages.
export function isWaiting(row: Row, log: LogState): boolean {
  if (log.index.has(delivery(row.item.id))) return false
  return !log.rows.some((r) => r.firstSeen > row.firstSeen && isKind(r.item, 'notice') && r.item.code === 'session_forked')
}

export function waitingWords(state: string): string {
  if (state === 'ended') return 'Not read. This session has ended.'
  if (state === 'running' || state === 'requires_action') return 'Waiting for this turn to end.'
  return 'Waiting. Nothing is running this session, so it hasn’t been read.'
}

// questionOf finds what an answer replies to. The question went out from this session,
// so here it's a message tool call, with the ID the daemon gave it in its result.
export function questionOf(id: string, log: LogState): { itemId: string; text: string } | undefined {
  for (const { item } of log.rows) {
    if (isKind(item, 'tool_call') && item.tool === 'message' && record(item.rawOutput)?.id === id) return { itemId: item.id, text: text(record(item.rawInput)?.text) }
    if (isKind(item, 'peer_message')) {
      const body = readBody(item.body)
      if (body.id === id) return { itemId: item.id, text: body.text }
    }
  }
  return undefined
}

// sendWord is how a message this session sent ended, for its tool row. A question to a
// parent can fail after it was sent, so that one keeps the plain word and the daemon's reason.
export function sendWord(item: ToolItem): { word: string; why?: string } | undefined {
  if (item.tool !== 'message') return undefined
  const asked = record(item.rawInput)?.type === 'ask'
  if (item.status === 'failed') return asked ? undefined : { word: 'Refused', why: 'The daemon didn’t take this message, so nobody got it.' }
  if (item.status === 'in_progress' && asked) return { word: 'Waiting for an answer' }
  if (record(item.rawOutput)?.waiting === true) return { word: 'Left waiting', why: 'Nothing was running that session, so this stays on its log until it next runs.' }
  return undefined
}
