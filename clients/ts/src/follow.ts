import type { ClosedError, OmniClient } from './client.js'
import type { SubscribeResult } from './generated.js'
import type { Delta, Entry } from './items.js'
import { applyDelta, applyEntry, initial, type LogState } from './log/reducer.js'

export type FollowOptions = {
  from?: number // omit for the snapshot and tail only
  state?: LogState // a store from an earlier connection, to carry on from its cursor
  deltas?: boolean
  onChange: (state: LogState, snapshot: SubscribeResult) => void
  onClose?: (error: ClosedError) => void
}

// follow keeps a LogState current for one session. It resubscribes itself after a
// gap. A closed connection ends it: call it again on a new client, with state.
export async function follow(client: OmniClient, sessionId: string, opts: FollowOptions): Promise<{ stop: () => void }> {
  let state = opts.state
  let snapshot: SubscribeResult
  let stopped = false
  let unsubscribe: (() => Promise<void>) | undefined

  const flush = () => {
    if (!stopped && state) opts.onChange(state, snapshot)
  }

  const open = async (from: number | undefined): Promise<void> => {
    // This runs as the result arrives, so the state is there for the first entry.
    const start = (result: SubscribeResult) => {
      snapshot = result
      state ??= initial(result.session, from ?? result.headSeq + 1)
    }
    const sub = await client.subscribe(
      { sessionId, from: from ?? null, deltas: opts.deltas ?? true },
      {
        onEntry: (entry) => {
          state = applyEntry(state as LogState, entry as Entry)
          flush()
        },
        onDelta: (delta) => {
          state = applyDelta(state as LogState, delta as Delta)
          flush()
        },
        onGap: () => {
          if (!stopped && state) void open(state.cursor + 1)
        },
      },
      start,
    )
    unsubscribe = sub.unsubscribe
    flush()
  }

  const unlisten = client.onClose((error) => {
    if (!stopped) opts.onClose?.(error)
  })
  await open(opts.state ? opts.state.cursor + 1 : opts.from)
  return {
    stop: () => {
      stopped = true
      unlisten()
      void unsubscribe?.().catch(() => {}) // the connection may already be gone
    },
  }
}
