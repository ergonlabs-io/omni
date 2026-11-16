import {
  type BrowserFrameParams,
  type BrowserState,
  type BrowserWatchParams,
  type BrowserWatchResult,
  type ClientInfo,
  type DeltaParams,
  type EntryParams,
  type ErrorData,
  type GapParams,
  type HelloResult,
  type Methods,
  PROTOCOL_VERSION,
  type SubscribeParams,
  type SubscribeResult,
  type UnfollowedParams,
  type WatchEscalationsParams,
  type WatchRemovedParams,
  type WatchResult,
  type WatchSessionParams,
} from './generated.js'
import type { Transport } from './transport.js'

export type Method = keyof Methods
export type MethodParams<M extends Method> = Methods[M]['params']
export type MethodResult<M extends Method> = Methods[M]['result']

// A daemon that is stopped still has its connections accepted by the kernel and
// just never answers, so every call has a deadline.
const DEFAULT_TIMEOUT_MS = 30_000

// RpcError is a refusal from the daemon. Branch on code, never on message.
export class RpcError extends Error {
  constructor(
    readonly rpcCode: number,
    message: string,
    readonly data: ErrorData | undefined,
  ) {
    super(message)
    this.name = 'RpcError'
  }

  get code(): string | undefined {
    return this.data?.code
  }
}

// ClosedError fails a call whose answer can't come. The call may have reached the
// daemon, which is what clientMsgId is for: retry with the same one.
export class ClosedError extends Error {
  constructor(cause?: Error) {
    super('connection to the daemon closed', { cause })
    this.name = 'ClosedError'
  }
}

export type SubscriptionHandlers = {
  onEntry?: (entry: EntryParams['entry']) => void
  onDelta?: (delta: DeltaParams) => void
  // The daemon closed this subscription. Subscribe again from the last seq seen.
  onGap?: (gap: GapParams) => void
  // A child of a tree that can't be followed. The subscription goes on without it.
  onUnfollowed?: (child: UnfollowedParams) => void
}

export type WatchHandlers = {
  onEscalations?: (change: WatchEscalationsParams) => void
  onSession?: (change: WatchSessionParams) => void
  onRemoved?: (change: WatchRemovedParams) => void
  // The daemon closed this watch. Watch again for a full snapshot.
  onResync?: () => void
}

// A browser pane's handlers (BR-31). A frame is a capture: draw it, keep nothing.
export type BrowserHandlers = {
  onState?: (state: BrowserState) => void
  onFrame?: (frame: BrowserFrameParams) => void
}

export type BrowserWatch = {
  result: BrowserWatchResult
  unwatch: () => Promise<void>
}

export type Watch = {
  result: WatchResult
  unwatch: () => Promise<void>
}

export type Subscription = {
  result: SubscribeResult
  unsubscribe: () => Promise<void>
}

type Pending = {
  resolve: (result: unknown) => void
  reject: (error: Error) => void
  timer: ReturnType<typeof setTimeout>
  onResult: ((result: never) => void) | undefined
}

export class OmniClient {
  private nextId = 1
  private readonly pending = new Map<number, Pending>()
  private readonly subscriptions = new Map<string, SubscriptionHandlers>()
  private readonly watches = new Map<string, WatchHandlers>()
  private readonly panes = new Map<string, BrowserHandlers>()
  private closedWith: ClosedError | undefined
  private readonly closeListeners = new Set<(error: ClosedError) => void>()
  hello!: HelloResult

  private constructor(private readonly transport: Transport) {
    transport.onFrame = (frame) => this.receive(frame)
    transport.onClose = (error) => this.closed(new ClosedError(error))
  }

  // connect takes over a transport and says hello, which has to be the first call.
  static async connect(
    transport: Transport,
    hello: { client: ClientInfo; capabilities?: string[]; credential?: string },
  ): Promise<OmniClient> {
    const client = new OmniClient(transport)
    try {
      client.hello = await client.call('daemon.hello', { protocol: PROTOCOL_VERSION, ...hello })
    } catch (error) {
      client.close()
      throw error
    }
    return client
  }

  call<M extends Method>(method: M, params: MethodParams<M>, opts?: { timeoutMs?: number }): Promise<MethodResult<M>> {
    return this.request(method, params, opts?.timeoutMs)
  }

  // subscribe registers the handlers as the result arrives, before any entry can,
  // so catch-up and tail need no buffering by the caller.
  async subscribe(
    params: SubscribeParams,
    handlers: SubscriptionHandlers,
    onResult?: (result: SubscribeResult) => void,
  ): Promise<Subscription> {
    const result = await this.request('session.subscribe', params, undefined, (r: SubscribeResult) => {
      this.subscriptions.set(r.subscriptionId, handlers)
      onResult?.(r)
    })
    return {
      result,
      unsubscribe: async () => {
        if (!this.subscriptions.delete(result.subscriptionId)) return
        await this.call('session.unsubscribe', { subscriptionId: result.subscriptionId })
      },
    }
  }

  // watch follows every session on the daemon, and takes no session's lease.
  async watch(handlers: WatchHandlers): Promise<Watch> {
    const result = await this.request('daemon.watch', {}, undefined, (r: WatchResult) => {
      this.watches.set(r.subscriptionId, handlers)
    })
    return {
      result,
      unwatch: async () => {
        if (!this.watches.delete(result.subscriptionId)) return
        await this.call('daemon.unwatch', { subscriptionId: result.subscriptionId })
      },
    }
  }

  // browserWatch follows a session's browser for a pane: its state, and with
  // frames: true the screencast too.
  async browserWatch(params: BrowserWatchParams, handlers: BrowserHandlers): Promise<BrowserWatch> {
    const result = await this.request('browser.watch', params, undefined, (r: BrowserWatchResult) => {
      this.panes.set(r.subscriptionId, handlers)
    })
    return {
      result,
      unwatch: async () => {
        if (!this.panes.delete(result.subscriptionId)) return
        await this.call('browser.unwatch', { subscriptionId: result.subscriptionId })
      },
    }
  }

  // onClose calls back once, on the connection's end, and returns how to stop.
  onClose(listener: (error: ClosedError) => void): () => void {
    this.closeListeners.add(listener)
    return () => this.closeListeners.delete(listener)
  }

  close(): void {
    this.transport.close()
    this.closed(new ClosedError())
  }

  private request<M extends Method>(
    method: M,
    params: MethodParams<M>,
    timeoutMs = DEFAULT_TIMEOUT_MS,
    onResult?: (result: MethodResult<M>) => void,
  ): Promise<MethodResult<M>> {
    if (this.closedWith) return Promise.reject(this.closedWith)
    const id = this.nextId++
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.pending.delete(id)
        reject(new ClosedError(new Error(`${method} timed out after ${timeoutMs}ms`)))
      }, timeoutMs)
      this.pending.set(id, {
        resolve: resolve as (result: unknown) => void,
        reject,
        timer,
        onResult: onResult as ((result: never) => void) | undefined,
      })
      this.transport.send(JSON.stringify({ jsonrpc: '2.0', id, method, params }))
    })
  }

  private receive(frame: string): void {
    const message = JSON.parse(frame)
    if (typeof message.method === 'string') this.notification(message.method, message.params)
    else this.response(message)
  }

  private response(message: {
    id: number
    result?: unknown
    error?: { code: number; message: string; data?: ErrorData }
  }): void {
    const call = this.pending.get(message.id)
    if (!call) return // it timed out
    this.pending.delete(message.id)
    clearTimeout(call.timer)
    if (message.error) {
      call.reject(new RpcError(message.error.code, message.error.message, message.error.data))
      return
    }
    call.onResult?.(message.result as never)
    call.resolve(message.result)
  }

  // A notification method this build doesn't know is skipped, like an unknown item.
  private notification(method: string, params: { subscriptionId: string }): void {
    const pane = this.panes.get(params.subscriptionId)
    if (pane) {
      if (method === 'browser.state') pane.onState?.((params as unknown as { state: BrowserState }).state)
      else if (method === 'browser.frame') pane.onFrame?.(params as unknown as BrowserFrameParams)
      return
    }
    const watch = this.watches.get(params.subscriptionId)
    if (watch) {
      if (method === 'daemon.session') watch.onSession?.(params as WatchSessionParams)
      else if (method === 'daemon.sessionRemoved') watch.onRemoved?.(params as WatchRemovedParams)
      else if (method === 'daemon.escalations') watch.onEscalations?.(params as WatchEscalationsParams)
      else if (method === 'daemon.resync') {
        this.watches.delete(params.subscriptionId)
        watch.onResync?.()
      }
      return
    }
    const sub = this.subscriptions.get(params.subscriptionId)
    if (!sub) return // it was unsubscribed while this was on its way
    if (method === 'session.entry') sub.onEntry?.((params as EntryParams).entry)
    else if (method === 'session.delta') sub.onDelta?.(params as DeltaParams)
    else if (method === 'session.unfollowed') sub.onUnfollowed?.(params as UnfollowedParams)
    else if (method === 'session.gap') {
      this.subscriptions.delete(params.subscriptionId)
      sub.onGap?.(params as GapParams)
    }
  }

  private closed(error: ClosedError): void {
    if (this.closedWith) return
    this.closedWith = error
    for (const call of this.pending.values()) {
      clearTimeout(call.timer)
      call.reject(error)
    }
    this.pending.clear()
    this.subscriptions.clear()
    this.watches.clear()
    this.panes.clear()
    for (const listener of this.closeListeners) listener(error)
    this.closeListeners.clear()
  }
}

// newMsgId makes a clientMsgId. Keep it for a retry: that's what makes one safe.
export const newMsgId = (): string => globalThis.crypto.randomUUID()

// InputMode is when a person's input reaches a native session's model, as
// session.submit's mode: 'steer' (the default) at the next request, after what is
// running finishes, or 'now', which cuts off the response being written and the
// calls that are safe to stop.
export type InputMode = 'steer' | 'now'
