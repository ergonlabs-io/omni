// Attaching a file. A client forwards bytes and shows what the daemon says back: what
// a file can do, how big it can be and what happens to it are all the daemon's.
import { type OmniClient, newMsgId } from './client.js'
import type { Artifact, ArtifactBeginParams, Part } from './generated.js'

export type UploadOptions = {
  sessionId?: string // what the file is for, or model for a session not started yet
  model?: string
  clientMsgId?: string // the same one carries an upload on after a dropped connection
  onProgress?: (sent: number) => void
}

// btoa takes a string of bytes, and a whole chunk won't fit in one call's arguments.
function toBase64(bytes: Uint8Array): string {
  const step = 0x8000
  let binary = ''
  for (let i = 0; i < bytes.length; i += step) binary += String.fromCharCode(...bytes.subarray(i, i + step))
  return btoa(binary)
}

// uploadArtifact sends a file to the daemon, a chunk at a time, and returns it as the
// daemon sees it. A refusal is an RpcError whose code is attachment_refused, and whose
// message is written to be shown.
export async function uploadArtifact(client: OmniClient, file: Blob & { name: string }, options: UploadOptions = {}): Promise<Artifact> {
  const params: ArtifactBeginParams = { clientMsgId: options.clientMsgId ?? newMsgId(), name: file.name, size: file.size }
  if (file.type) params.mediaType = file.type
  if (options.sessionId) params.sessionId = options.sessionId
  if (options.model) params.model = options.model
  const begun = await client.call('artifact.begin', params)
  let offset = begun.next
  while (offset < file.size) {
    const chunk = await file.slice(offset, offset + begun.maxChunkBytes).arrayBuffer()
    const { next } = await client.call('artifact.write', { id: begun.id, offset, data: toBase64(new Uint8Array(chunk)) })
    offset = next
    options.onProgress?.(offset)
  }
  const { artifact } = await client.call('artifact.finish', { id: begun.id })
  return artifact
}

// artifactPart refers to a finished upload in input.
export const artifactPart = (id: string): Part => ({ type: 'artifact', artifact: { id } })

// filesOf is the files a message came with. A part that has one is the daemon's note to
// the model, so a client shows it as the file and never as words.
export const filesOf = (content: Part[] | null | undefined): Artifact[] => (content ?? []).flatMap((p) => (p.artifact ? [p.artifact] : []))

// wordsOf is what was said in a message, without those notes.
export const wordsOf = (content: Part[] | null | undefined): string => (content ?? []).filter((p) => !p.artifact).map((p) => p.text ?? '').join('\n')

// fileSize says a size the way the daemon's limits are written.
export function fileSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}
