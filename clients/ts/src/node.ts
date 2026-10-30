// The transport for Node and Electron's main process: a WebSocket on the daemon's
// Unix socket. A browser can't open one, so this stays out of the package's root.
import { homedir } from 'node:os'
import { join } from 'node:path'
import WebSocket from 'ws'
import type { Transport } from './transport.js'

// The daemon's frame limit, and the only kind of Origin it lets through.
const MAX_FRAME = 16 << 20
const ORIGIN = 'omni://local'

// socketPath is where a daemon with this home listens.
export function socketPath(home = process.env.OMNI_HOME ?? join(homedir(), '.omni')): string {
  return join(home, 'run', 'daemon.sock')
}

export function connectSocket(socket: string, opts?: { timeoutMs?: number }): Promise<Transport> {
  return new Promise((resolve, reject) => {
    const ws = new WebSocket(`ws+unix:${socket}:/`, {
      origin: ORIGIN,
      maxPayload: MAX_FRAME,
      handshakeTimeout: opts?.timeoutMs ?? 5_000,
    })
    ws.once('error', reject)
    ws.once('open', () => {
      ws.off('error', reject)
      let failure: Error | undefined
      const transport: Transport = {
        send: (frame) => ws.send(frame),
        close: () => ws.close(),
        onFrame: undefined,
        onClose: undefined,
      }
      ws.on('message', (data) => transport.onFrame?.(data.toString()))
      ws.on('error', (error) => {
        failure = error
      })
      ws.on('close', () => transport.onClose?.(failure))
      resolve(transport)
    })
  })
}
