// A transport moves whole JSON-RPC frames. The client doesn't care what carries
// them: a WebSocket in Node (see ./node), or Electron IPC for a renderer that has
// no socket of its own.
export interface Transport {
  send(frame: string): void
  close(): void
  // Set once, before the first frame is sent. A transport delivers frames in order.
  onFrame: ((frame: string) => void) | undefined
  onClose: ((error?: Error) => void) | undefined
}
