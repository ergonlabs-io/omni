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
const MAX_ABANDONED = 256 // timed-out subscribes kept, to give back a late answer

// The notifications this build acts on, so that any other is skipped.
const NOTIFICATIONS = new Set([
  'browser.state',
  'browser.frame',
  'daemon.session',
  'daemon.sessionRemoved',
  'daemon.escalations',
  'daemon.resync',
  'session.entry',
  'session.delta',
  'session.unfollowed',
  'session.gap',
])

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

// TimeoutError fails a call the daemon didn't answer in time. The connection may
// well be up, and the call may still be carried out: retry with the same clientMsgId.
export class TimeoutError extends Error {
  constructor(
    readonly method: string,
    readonly timeoutMs: number,
  ) {
    super(`${method} got no answer from the daemon in ${timeoutMs}ms`)
    this.name = 'TimeoutError'
  }
}

// BadFrame is a frame from the daemon that this build can't make sense of.
class BadFrame extends Error {
  constructor(message: string, cause?: unknown) {
    super(message, { cause })
    this.name = 'BadFrame'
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
  onLate: ((result: never) => void) | undefined
}

export class OmniClient {
  private nextId = 1
  private readonly pending = new Map<number, Pending>()
  // What to do with an answer that comes after its call timed out, for the calls
  // that leave something on the daemon (a subscription) which nobody now holds.
  private readonly abandoned = new Map<number, (result: never) => void>()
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
    const result = await this.request(
      'session.subscribe',
      params,
      undefined,
      (r: SubscribeResult) => {
        this.subscriptions.set(r.subscriptionId, handlers)
        try {
          onResult?.(r)
        } catch (error) {
          // The caller gets the error and no Subscription, so nobody could undo this.
          this.subscriptions.delete(r.subscriptionId)
          this.release('session.unsubscribe', r.subscriptionId)
          throw error
        }
      },
      (r) => this.release('session.unsubscribe', r.subscriptionId),
    )
    return {
      result,
      unsubscribe: async () => {
        if (!this.subscriptions.delete(result.subscriptionId)) return
        await this.call('session.unsubscribe', { subscriptionId: result.subscriptionId })
      },
    }
  }

  // watch follows every session on the daemon, and takes no session's lease. Like
  // subscribe, it calls onResult as the result arrives, before any change can.
  async watch(handlers: WatchHandlers, onResult?: (result: WatchResult) => void): Promise<Watch> {
    const result = await this.request(
      'daemon.watch',
      {},
      undefined,
      (r: WatchResult) => {
        this.watches.set(r.subscriptionId, handlers)
        try {
          onResult?.(r)
        } catch (error) {
          this.watches.delete(r.subscriptionId)
          this.release('daemon.unwatch', r.subscriptionId)
          throw error
        }
      },
      (r) => this.release('daemon.unwatch', r.subscriptionId),
    )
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
    const result = await this.request(
      'browser.watch',
      params,
      undefined,
      (r: BrowserWatchResult) => {
        this.panes.set(r.subscriptionId, handlers)
      },
      (r) => this.release('browser.unwatch', r.subscriptionId),
    )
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
    onLate?: (result: MethodResult<M>) => void,
  ): Promise<MethodResult<M>> {
    if (this.closedWith) return Promise.reject(this.closedWith)
    const id = this.nextId++
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.pending.delete(id)
        if (onLate) {
          this.abandoned.set(id, onLate as (result: never) => void)
          // A daemon that never answers would otherwise grow this without end.
          if (this.abandoned.size > MAX_ABANDONED) this.abandoned.delete(this.abandoned.keys().next().value as number)
        }
        reject(new TimeoutError(method, timeoutMs))
      }, timeoutMs)
      this.pending.set(id, {
        resolve: resolve as (result: unknown) => void,
        reject,
        timer,
        onResult: onResult as ((result: never) => void) | undefined,
        onLate: onLate as ((result: never) => void) | undefined,
      })
      this.transport.send(JSON.stringify({ jsonrpc: '2.0', id, method, params }))
    })
  }

  private receive(frame: string): void {
    // A frame that can't be read, or has the wrong shape, may be an entry the log
    // will now have a hole for, and a hole never heals. So the connection ends, and
    // follow reconnects from its cursor. Only a method this build doesn't know is
    // skipped. A throw from an app's own callback is not the frame's fault: it goes on
    // up as it always did, and the connection stays.
    try {
      let message: { method?: unknown; params?: unknown }
      try {
        message = JSON.parse(frame)
      } catch (error) {
        throw new BadFrame('a frame that is not JSON', error)
      }
      if (typeof message !== 'object' || message === null) throw new BadFrame('a frame that is not an object')
      if (typeof message.method === 'string') this.notification(message.method, message.params)
      else this.response(message as Parameters<OmniClient['response']>[0])
    } catch (error) {
      if (!(error instanceof BadFrame)) throw error
      this.closed(new ClosedError(error))
      this.transport.close()
    }
  }

  private response(message: {
    id: number
    result?: unknown
    error?: { code: number; message: string; data?: ErrorData }
  }): void {
    const call = this.pending.get(message.id)
    if (!call) {
      // It timed out. A subscription it opened would otherwise stay on the daemon.
      const late = this.abandoned.get(message.id)
      this.abandoned.delete(message.id)
      if (late && !message.error && message.result) late(message.result as never)
      return
    }
    this.pending.delete(message.id)
    clearTimeout(call.timer)
    if (message.error) {
      call.reject(new RpcError(message.error.code, message.error.message, message.error.data))
      return
    }
    try {
      call.onResult?.(message.result as never)
    } catch (error) {
      call.reject(error instanceof Error ? error : new Error(String(error)))
      return
    }
    call.resolve(message.result)
  }

  // A notification method this build doesn't know is skipped, like an unknown item.
  private notification(method: string, raw: unknown): void {
    if (!NOTIFICATIONS.has(method)) return
    if (typeof raw !== 'object' || raw === null) throw new BadFrame(`${method} without params`)
    const params = raw as { subscriptionId: string }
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
    if (method === 'session.entry') {
      const { entry } = params as EntryParams
      if (typeof entry !== 'object' || entry === null || typeof entry.seq !== 'number') throw new BadFrame('session.entry without an entry')
      sub.onEntry?.(entry)
    }
    else if (method === 'session.delta') sub.onDelta?.(params as DeltaParams)
    else if (method === 'session.unfollowed') sub.onUnfollowed?.(params as UnfollowedParams)
    else if (method === 'session.gap') {
      this.subscriptions.delete(params.subscriptionId)
      sub.onGap?.(params as GapParams)
    }
  }

  // release gives back a subscription whose call timed out before its answer came.
  private release(method: 'session.unsubscribe' | 'daemon.unwatch' | 'browser.unwatch', subscriptionId: string): void {
    if (this.closedWith) return
    this.call(method, { subscriptionId }).catch(() => {}) // the connection may be going
  }

  private closed(error: ClosedError): void {
    if (this.closedWith) return
    this.closedWith = error
    for (const call of this.pending.values()) {
      clearTimeout(call.timer)
      call.reject(error)
    }
    this.pending.clear()
    this.abandoned.clear()
    this.subscriptions.clear()
    this.watches.clear()
    this.panes.clear()
    for (const listener of this.closeListeners) {
      try {
        listener(error)
      } catch {
        // One listener's failure must not skip the rest, or leave the transport open.
      }
    }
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
