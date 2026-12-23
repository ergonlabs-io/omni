import { OmniClient, RpcError, type Transport } from '@ergonlabs/omni-client'
import type { ApproveAnswer, ApproveInput } from '../../main/approve'
import type { UnlockAnswer, UnlockInput } from '../../main/documentPassword'
import type { ChromeInstallResult } from '../../main/chromeInstall'
import type { ChromeReady } from '../../main/chromeReady'
import type { KeyAddAnswer, KeyAddInput } from '../../main/keyAdd'
import type { Prefs } from '../../main/prefs'
import type { DaemonStatus, Outcome } from '../../main/refresh'
import type { Check } from '../../main/startup'
import type { ConnectionState } from './Connection'
import { connectionStates, mismatchState } from './Connection'

export type DaemonBridge = {
  check(retry?: boolean): Promise<Check>
  status?(): Promise<DaemonStatus>
  restart?(): Promise<{ outcome?: Outcome; problem?: string }>
  checkUpdates?(): Promise<void>
  showLog?(): Promise<string | undefined> // why it couldn't, if it couldn't
  connect(): Promise<number>
  send(id: number, frame: string): void
  close(id: number): void
  onFrame(listener: (id: number, frame: string) => void): void
  onClosed(listener: (id: number) => void): void
}

declare global {
  interface Window {
    omni?: {
      fromSource?: boolean
      chrome?: {
        available: boolean
        install(): Promise<ChromeInstallResult>
        onOutput(listener: (line: string) => void): () => void
        ready?(): Promise<ChromeReady>
        onReady?(listener: (state: ChromeReady) => void): () => void
        download?(): Promise<void>
      }
      openExternal(url: string): Promise<void>
      openDocument?(sessionId: string, path: string): Promise<string | undefined>
      clipboard?: { writeText(text: string): Promise<boolean>; writeImage(png: Uint8Array): Promise<boolean> }
      daemon?: DaemonBridge
      pickFolder(): Promise<string | undefined>
      cliPath?(): Promise<string | undefined>
      setOpenSession(id: string | undefined): void
      onOpenSession(listener: (id: string) => void): void
      onOpenSettings?(listener: () => void): void
      takeOpenSettings?(): Promise<boolean>
      takeOpenSession(): Promise<string | undefined>
      prefs?: { get(): Promise<Prefs | undefined>; set(next: Prefs): Promise<Prefs | undefined> }
      documents?: { unlock(input: UnlockInput): Promise<UnlockAnswer> }
      approvals?: { decide(input: ApproveInput): Promise<ApproveAnswer>; point?(approvalId: string | null, decision?: string): void }
      keys?: { add(input: KeyAddInput): Promise<KeyAddAnswer> }
      gateways?: { setKey(input: { name: string; key: string }): Promise<{ ok: true } | { ok: false; problem: string; code?: string }> }
      diskImage?: { where(): Promise<string>; move(): Promise<string | undefined> }
    }
  }
}

// ipcTransport carries the protocol over the bridge. Frames from an earlier
// connection are dropped by id.
export async function ipcTransport(bridge: DaemonBridge): Promise<Transport> {
  let current: Transport | undefined
  let id = 0
  bridge.onFrame((from, frame) => {
    if (from === id) current?.onFrame?.(frame)
  })
  bridge.onClosed((from) => {
    if (from === id) current?.onClose?.()
  })
  id = await bridge.connect()
  const opened = id
  current = {
    send: (frame) => bridge.send(opened, frame),
    close: () => bridge.close(opened),
    onFrame: undefined,
    onClose: undefined,
  }
  return current
}

const RETRY_MS = 2000
// A mismatch is fixed by updating one side, which takes a while: an update, or the
// command line restarting its daemon. So it is tried again, less often.
const MISMATCH_RETRY_MS = 5000
const state = (id: string) => connectionStates.find((c) => c.id === id) as ConnectionState

// A check that isn't answering, as the screen for it.
const troubleFor = (check: Exclude<Check, { state: 'answering' }>): ConnectionState => ({
  ...state(check.state),
  detail: 'detail' in check ? check.detail : undefined,
})

export type Connected = { stop(): void; retry(): void; act(trouble: ConnectionState): void }

// The daemon reads who connected once, as the connection arrives. When it couldn't
// tell, it refuses what's sent on that connection (reasonCode caller_unknown), so the
// connection is closed here and a new one is made. The refusal still reaches whoever
// called, whose words say to send it again: nothing is sent twice on its own.
function reconnectIfUnknown(client: OmniClient) {
  const call = client.call.bind(client)
  client.call = ((...args: Parameters<OmniClient['call']>) =>
    call(...args).catch((error: unknown) => {
      if (error instanceof RpcError && error.data?.reasonCode === 'caller_unknown') client.close()
      throw error
    })) as OmniClient['call']
}

// keepConnected holds one client open, trying again until stopped. The startup check
// comes first each time, and only a retry can start a daemon again after a failure. A
// protocol mismatch says which side is older and how to fix it, and is tried again, so
// it connects once someone updates or restarts the older side.
export function keepConnected(
  bridge: DaemonBridge,
  on: (client: OmniClient | undefined, trouble: ConnectionState | undefined) => void,
): Connected {
  let stopped = false
  let client: OmniClient | undefined
  let timer: ReturnType<typeof setTimeout> | undefined
  let everUp = false
  let version: string | undefined // this app's, which it gives the daemon
  let note: string | undefined // what came of the last Restart, until it connects
  let shown: ConnectionState | undefined
  const show = (t: ConnectionState | undefined) => {
    shown = t
    on(undefined, t)
  }

  const attempt = async (retry = false) => {
    try {
      const check = await bridge.check(retry)
      if (stopped) return
      if (check.state !== 'answering') {
        show(troubleFor(check))
        timer = setTimeout(attempt, RETRY_MS)
        return
      }
      version ??= (await bridge.status?.().catch(() => undefined))?.app ?? 'unknown'
      client = await OmniClient.connect(await ipcTransport(bridge), {
        client: { name: 'omni-desktop', version },
        capabilities: ['deltas'],
      })
    } catch (error) {
      if (stopped) return
      if (error instanceof RpcError && error.code === 'version_mismatch') {
        const status = await bridge.status?.().catch(() => undefined)
        if (stopped) return
        const data = error.data as { update?: string; range?: { oldest: number; newest: number } } | undefined
        show({ ...mismatchState({ message: error.message, update: data?.update, range: data?.range }, status), note })
        timer = setTimeout(attempt, MISMATCH_RETRY_MS)
        return
      }
      show(state(everUp ? 'reconnecting' : 'unreachable'))
      timer = setTimeout(attempt, RETRY_MS)
      return
    }
    if (stopped) {
      client.close()
      return
    }
    reconnectIfUnknown(client)
    everUp = true
    note = undefined
    shown = undefined
    on(client, undefined)
    client.onClose(() => {
      if (stopped) return
      show(state('reconnecting'))
      timer = setTimeout(attempt, RETRY_MS)
    })
  }

  const retry = () => {
    clearTimeout(timer)
    show(state('connecting'))
    void attempt(true)
  }

  show(state('connecting'))
  void attempt()
  return {
    stop: () => {
      stopped = true
      clearTimeout(timer)
      client?.close()
    },
    retry,
    // The connection screen's button: try again, restart an older daemon, or look for
    // an update of this app.
    act: (trouble) => {
      if (trouble.act === 'update') {
        void bridge.checkUpdates?.()
        return
      }
      if (trouble.act !== 'restart' || !bridge.restart) return retry()
      clearTimeout(timer)
      show({ ...trouble, working: true, note: undefined })
      void bridge.restart().then(
        (r) => (note = r.problem),
        (e: unknown) => (note = e instanceof Error ? e.message : String(e)),
      ).then(() => {
        if (stopped) return
        if (shown?.working) show({ ...trouble, working: false, note })
        void attempt()
      })
    },
  }
}
