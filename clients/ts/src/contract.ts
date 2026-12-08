// A round trip against a real daemon. Client repos run this with their own
// transport, so a change on either side fails there and not in front of a person.
import { artifactPart, uploadArtifact, wordsOf, filesOf } from './artifacts.js'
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
    const served = await client.call('daemon.methods', {})
    if (!(served.methods ?? []).some((m) => m.name === 'session.create' && m.allowed && m.stability === 'stable')) {
      fail('daemon.methods left out session.create')
    }

    const status = await client.call('daemon.status', {})
    if (typeof status.ready !== 'boolean' || !status.sandbox.state) fail('daemon.status said nothing')
    if (!status.model.ready && !status.model.problem) fail('daemon.status gave no reason')

    const settings = await client.call('daemon.settings', {})
    if (!settings.data.home || !settings.sandbox.rules?.length) fail('daemon.settings said nothing')
    const models = await client.call('model.list', {})
    if (!Array.isArray(models.models)) fail('model.list gave no list')
    const agents = await client.call('agent.status', {})
    if (!agents.agents?.every((a) => a.name && a.state && a.login)) fail('agent.status left something out')
    const noAgent = await client.call('agent.command', { agent: 'nosuch', path }).then(() => undefined, (e: RpcError) => e)
    if (noAgent?.code !== 'invalid_params') fail(`agent.command took an agent that isn't one: ${noAgent?.code}`)

    const { session } = await client.call('session.create', { clientMsgId: newMsgId(), path, name: 'contract' })
    if (!session.id) fail('session.create gave no id')

    const got = await client.call('session.get', { sessionId: session.id })
    if (got.session.id !== session.id) fail('session.get found another session')

    const { limits, verdict } = await client.call('artifact.check', { name: 'shot.png', size: 4, sessionId: session.id })
    if (!(limits.maxFileBytes > 0) || verdict?.usable !== false || !verdict.problem) fail('artifact.check said nothing about an image')
    const bytes = 'x'.repeat(limits.maxChunkBytes + 5) // more than one chunk
    const file = Object.assign(new Blob([bytes]), { name: 'notes.txt' })
    const uploaded = await uploadArtifact(client, file, { sessionId: session.id })
    if (uploaded.size !== bytes.length || uploaded.name !== 'notes.txt') fail('artifact.finish gave back another file')
    await client.call('artifact.discard', { id: uploaded.id })
    const gone = await client.call('session.submit', { sessionId: session.id, clientMsgId: newMsgId(), input: { content: [artifactPart(uploaded.id)] } }).then(
      () => undefined,
      (e: unknown) => e,
    )
    if (!(gone instanceof RpcError) || gone.code !== 'not_found') fail('a discarded file could still be sent')
    if (wordsOf([{ type: 'text', text: 'note', artifact: { id: 'a' } }, { type: 'text', text: 'hi' }]) !== 'hi' || filesOf([{ type: 'text', artifact: { id: 'a' } }]).length !== 1) fail('a file note read as words')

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

    // A read gives entries from any point.
    const read = await client.call('session.read', { sessionId: session.id, from: 1 })
    const last = read.entries?.at(-1) ?? fail('session.read gave no entries')
    if (read.next !== last.seq + 1) fail('session.read said the wrong next')

    // A fresh replay from the start sees the same log, the first entry included. It
    // is waited for until it has come as far as the read and the first feed did.
    const upTo = Math.max(last.seq, state?.cursor ?? 0)
    let replayed: LogState | undefined
    let caughtUp: () => void
    const reached = new Promise<void>((resolve) => (caughtUp = resolve))
    const again = await follow(client, session.id, {
      from: 0,
      onChange: (s) => {
        replayed = s
        if (s.cursor >= upTo) caughtUp()
      },
    })
    await Promise.race([reached, new Promise((_, no) => setTimeout(() => no(new Error(`contract: a replay from 0 never reached entry ${upTo}`)), 10_000))])
    again.stop()
    const rows = (s: LogState | undefined) => s?.rows.map((r) => r.item.id) ?? []
    if (!rows(state).every((id) => rows(replayed).includes(id))) fail('a replay from 0 lost entries')
    const readIds = (read.entries ?? []).map((e) => (e.item as { id: string }).id)
    if (!readIds.every((id) => rows(replayed).includes(id))) fail('session.read left out entries')

    const refused = await client.call('session.get', { sessionId: 'ses_none' }).catch((e: unknown) => e)
    if (!(refused instanceof RpcError) || refused.code !== 'not_found') fail(`unknown session: ${String(refused)}`)
  } finally {
    client.close()
  }
}
