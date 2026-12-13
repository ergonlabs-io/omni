import { useEffect, useMemo, useState } from 'react'
import { isKind, type LogState, type OmniClient } from '@ergonlabs/omni-client'
import { resolveSender, type Sender } from './peerMessage'

// useSenders asks the daemon who sent the messages on a log. `names` changes when a
// session is renamed or deleted, because that's when an answer stops being true.
export function useSenders(client: OmniClient | undefined, log: LogState, names: string): ReadonlyMap<string, Sender> {
  const [senders, setSenders] = useState<ReadonlyMap<string, Sender>>(new Map())
  const ids = useMemo(() => [...new Set(log.rows.flatMap((r) => (isKind(r.item, 'peer_message') ? [r.item.from] : [])))].join('\n'), [log.rows])

  useEffect(() => {
    if (!client || !ids) return
    let stopped = false
    for (const id of ids.split('\n')) {
      const resolve = async (address: string) => (await client.call('session.resolve', { address })).session
      void resolveSender(resolve, id).then((sender) => {
        if (sender && !stopped) setSenders((known) => new Map(known).set(id, sender))
      })
    }
    return () => {
      stopped = true
    }
  }, [client, ids, names])
  return senders
}
