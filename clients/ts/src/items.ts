// The item union, which the generator can't derive from the schema's if/then.
import type {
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
