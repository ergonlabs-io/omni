// The item union, which the generator can't derive from the schema's if/then.
import type {
  Activity,
  ApprovalDecision,
  ApprovalRequest,
  AssistantMessage,
  ChildSession,
  Compaction,
  Diff,
  DocumentCheck,
  FolderGrant,
  GitWriteGrant,
  MCPServer,
  MCPSignIn,
  NetworkGrant,
  Notice,
  PeerMessage,
  Reasoning,
  Result,
  Sharing,
  Taint,
  Task,
  Todo,
  Tombstone,
  ToolCall,
  Usage,
  UserMessage,
} from './generated.js'

type Tagged<K extends string, B> = B & { kind: K; id: string }

export type KnownItem =
  | Tagged<'user_message', UserMessage>
  | Tagged<'assistant_message', AssistantMessage>
  | Tagged<'reasoning', Reasoning>
  | Tagged<'tool_call', ToolCall>
  | Tagged<'diff', Diff>
  | Tagged<'document_check', DocumentCheck>
  | Tagged<'todo', Todo>
  | Tagged<'approval_request', ApprovalRequest>
  | Tagged<'approval_decision', ApprovalDecision>
  | Tagged<'peer_message', PeerMessage>
  | Tagged<'task', Task>
  | Tagged<'child_session', ChildSession>
  | Tagged<'result', Result>
  | Tagged<'usage', Usage>
  | Tagged<'compaction', Compaction>
  | Tagged<'sharing', Sharing>
  | Tagged<'taint', Taint>
  | Tagged<'notice', Notice>
  | Tagged<'folder_grant', FolderGrant>
  | Tagged<'network_grant', NetworkGrant>
  | Tagged<'git_write_grant', GitWriteGrant>
  | Tagged<'mcp_sign_in', MCPSignIn>
  | Tagged<'mcp_server', MCPServer>
  | Tagged<'activity', Activity>
  | Tagged<'tombstone', Tombstone>

// Every kind in the union, as values. The record is typed by the union, so adding a
// kind to one and not the other doesn't compile; items.test.ts checks the list
// against the daemon's schema.
const KIND_SET: Record<KnownItem['kind'], true> = {
  user_message: true,
  assistant_message: true,
  reasoning: true,
  tool_call: true,
  diff: true,
  document_check: true,
  todo: true,
  approval_request: true,
  approval_decision: true,
  peer_message: true,
  task: true,
  child_session: true,
  result: true,
  usage: true,
  compaction: true,
  sharing: true,
  taint: true,
  notice: true,
  folder_grant: true,
  network_grant: true,
  git_write_grant: true,
  mcp_sign_in: true,
  mcp_server: true,
  activity: true,
  tombstone: true,
}
export const KNOWN_KINDS: readonly string[] = Object.keys(KIND_SET)

// Any kind this build doesn't know, which the protocol says is never fatal.
export type UnknownItem = { kind: string; id: string; [field: string]: unknown }

export type Item = KnownItem | UnknownItem

export type Entry = {
  seq: number
  sessionId: string
  epoch: number
  emittedAtMs: number
  turnId?: string | null
  item: Item
}

export type Delta = { sessionId: string; itemId: string; field: string; text: string; attempt?: number }

export const isKind = <K extends KnownItem['kind']>(item: Item, kind: K): item is Extract<KnownItem, { kind: K }> =>
  item.kind === kind
