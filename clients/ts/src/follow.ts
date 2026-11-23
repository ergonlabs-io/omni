import type { OmniClient } from './client.js'
import type { SubscribeResult } from './generated.js'
import type { Delta, Entry } from './items.js'
import { applyDelta, applyEntry, initial, prepend, type LogState } from './log/reducer.js'

export type FollowOptions = {
  from?: number // omit for the snapshot and tail only
  state?: LogState // a store from an earlier connection, to carry on from its cursor
  deltas?: boolean
  onChange: (state: LogState, snapshot: SubscribeResult) => void
  // The feed has ended, once. Either the connection closed, or a resubscribe after a
  // gap failed (the session is gone, or the daemon didn't answer), in which case the
  // connection may still be up. Either way follow doesn't carry on: call it again.
  onClose?: (error: Error) => void
}

const EARLIER = 500 // entries one call to earlier() reads

export type Following = {
  stop: () => void
  // earlier loads the next stretch of history in front of what is loaded, and says
  // when it has. A failure leaves the store as it was, so the call can be made again.
  earlier: (count?: number) => Promise<void>
}

// follow keeps a LogState current for one session. It resubscribes itself after a
// gap. A closed connection ends it: call it again on a new client, with state.
export async function follow(client: OmniClient, sessionId: string, opts: FollowOptions): Promise<Following> {
  let state = opts.state
  let snapshot: SubscribeResult
  let stopped = false
  let unsubscribe: (() => Promise<void>) | undefined
  let ended = false
  let opened = false // onClose is for a feed the caller has, so not before the first open is done
  let early: Error | undefined // how it ended before then, to tell once it has
  let unlisten: () => void = () => {}

  // end tells onClose, once, whichever way the feed ended first.
  const end = (error: Error) => {
    if (ended || stopped) return
    if (!opened) {
      early ??= error
      return
    }
    ended = true
    unlisten()
    opts.onClose?.(error)
  }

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
          if (stopped || !state) return
          open(state.cursor + 1).catch((error: unknown) => end(error instanceof Error ? error : new Error(String(error))))
        },
      },
      start,
    )
    if (stopped) {
      // stop() ran while this was in flight, so it has nothing of this one to undo.
      void sub.unsubscribe().catch(() => {})
      return
    }
    unsubscribe = sub.unsubscribe
    flush()
  }

  unlisten = client.onClose((error) => end(error))
  await open(opts.state ? opts.state.cursor + 1 : opts.from).catch((error: unknown) => {
    ended = true
    unlisten() // the caller gets this error, so nothing is left to tell onClose about
    throw error
  })
  opened = true
  if (early) end(early)
  let reading: Promise<void> | undefined
  const earlier = (count = EARLIER): Promise<void> =>
    (reading ??= (async () => {
      const at = state?.windowStart ?? 0
      if (!state || at <= 0) return
      // Entries start at seq 1, and a read may come back short, so ask until the gap is filled.
      const from = Math.max(1, at - count)
      const entries: Entry[] = []
      for (let next = from; next < at; ) {
        const page = await client.call('session.read', { sessionId, from: next, limit: at - next })
        const got = (page.entries ?? []) as Entry[]
        if (got.length === 0 || page.next <= next) throw new Error(`The log has nothing at entry ${next}.`)
        entries.push(...got)
        next = page.next
      }
      // Live entries have come in the meantime and moved the cursor, never the window.
      if (!stopped && state && state.windowStart === at) {
        state = prepend(state, from, entries)
        flush()
      }
    })().finally(() => {
      reading = undefined
    }))
  return {
    stop: () => {
      stopped = true
      unlisten()
      void unsubscribe?.().catch(() => {}) // the connection may already be gone
    },
    earlier,
  }
}
