// A round trip against a real daemon. Client repos run this with their own
// transport, so a change on either side fails there and not in front of a person.
import { OmniClient, RpcError, newMsgId } from './client.js'
import { follow } from './follow.js'
import { PROTOCOL_VERSION } from './generated.js'
import { followRoster, type Roster } from './roster.js'
import { isKind } from './items.js'
import type { LogState } from './log/reducer.js'
import type { Transport } from './transport.js'

const fail = (what: string): never => {
  throw new Error(`contract: ${what}`)
}

// runContract needs a transport fresh from connecting, and a path the daemon may
// make a project of. It creates one session and leaves it there.
export async function runContract(transport: Transport, path: string): Promise<void> {
  const client = await OmniClient.connect(transport, { client: { name: 'contract', version: '0' } })
  try {
    if (client.hello.protocol !== PROTOCOL_VERSION) fail(`protocol ${client.hello.protocol}`)

    const status = await client.call('daemon.status', {})
    if (typeof status.ready !== 'boolean' || !status.sandbox.state) fail('daemon.status said nothing')
    if (!status.model.ready && !status.model.problem) fail('daemon.status gave no reason')

    const settings = await client.call('daemon.settings', {})
    if (!settings.data.home || !settings.sandbox.rules?.length) fail('daemon.settings said nothing')
    const models = await client.call('model.list', {})
    if (!Array.isArray(models.models)) fail('model.list gave no list')
    const agents = await client.call('agent.status', {})
    if (!agents.agents?.every((a) => a.name && a.state && a.login)) fail('agent.status left something out')

    const { session } = await client.call('session.create', { clientMsgId: newMsgId(), path, name: 'contract' })
    if (!session.id) fail('session.create gave no id')

    const got = await client.call('session.get', { sessionId: session.id })
    if (got.session.id !== session.id) fail('session.get found another session')

    const listed = await client.call('session.list', { limit: 10 })
    if (!listed.sessions?.some((s) => s.id === session.id)) fail('session.list left out the new session')

    let roster: Roster | undefined
    const watching = await followRoster(client, (r) => (roster = r))
    if (!roster?.sessions.has(session.id)) fail('the roster left out the new session')

    let state: LogState | undefined
    let arrived: () => void
    const sent = new Promise<void>((resolve) => (arrived = resolve))
    const feed = await follow(client, session.id, {
      from: 0,
      onChange: (s) => {
        state = s
        if (s.rows.some((r) => isKind(r.item, 'user_message'))) arrived()
      },
    })
    const input = { content: [{ type: 'text', text: 'contract' }] }
    await client.call('session.submit', { sessionId: session.id, clientMsgId: newMsgId(), input })
    await Promise.race([sent, new Promise((_, no) => setTimeout(() => no(new Error('contract: no entry came')), 10_000))])
    feed.stop()
    for (let i = 0; i < 100 && !roster?.sessions.get(session.id)?.lastSeq; i++) {
      await new Promise((resolve) => setTimeout(resolve, 100))
    }
    if (roster?.sessions.get(session.id)?.lastSeq === 0) fail('the roster never saw the prompt')
    watching.stop()

    // A fresh replay from the start sees the same log, the first entry included.
    let replayed: LogState | undefined
    const again = await follow(client, session.id, { from: 0, onChange: (s) => (replayed = s) })
    await new Promise((resolve) => setTimeout(resolve, 100))
    again.stop()
    const rows = (s: LogState | undefined) => s?.rows.map((r) => r.item.id) ?? []
    if (!rows(state).every((id) => rows(replayed).includes(id))) fail('a replay from 0 lost entries')

    const refused = await client.call('session.get', { sessionId: 'ses_none' }).catch((e: unknown) => e)
    if (!(refused instanceof RpcError) || refused.code !== 'not_found') fail(`unknown session: ${String(refused)}`)
  } finally {
    client.close()
  }
}
