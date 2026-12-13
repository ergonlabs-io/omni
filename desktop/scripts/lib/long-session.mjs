// A session of real entries, for the scripts that need a long one: the same turn over and
// over, which is what a real session is mostly made of. Real daemon, loopback model.
import { until } from './scratch.mjs'

export const PROSE = `The handler returned **500** on validation failures, so I added a typed error and mapped it to 422.

\`\`\`go
func Validate(o Order) error {
	if o.Total < 0 {
		return ErrBadTotal
	}
	return nil
}
\`\`\`

- \`api/errors.go\` holds the new error
- \`api/orders.go\` maps it, and the tests cover both paths

That also means the two call sites in \`api/refunds.go\` can go, and the suite passes as it did before.`

export const REPLY = Array.from({ length: 40 }, (_, i) => `Paragraph ${i}. ${PROSE}`).join('\n\n')


// buildLongSession drives turns until the log has `entries` entries.
export async function buildLongSession({ c, model, project, entries, name = 'long-session' }) {
  const started = Date.now()
  const { session } = await c.call('session.create', { clientMsgId: 'long', path: project, name })
  const idle = (id) => until('the turn', async () => (await c.call('session.get', { sessionId: id })).session.state === 'idle', 60_000)
  let lastSeq = 0
  for (let turn = 0; lastSeq < entries; turn++) {
    model.script.push({ run: 'printf "ok\\n"' }, { say: PROSE })
    await c.call('session.submit', { sessionId: session.id, clientMsgId: `turn-${turn}`, input: { content: [{ type: 'text', text: `Step ${turn}: add the check and run the tests.` }] } })
    await idle(session.id)
    lastSeq = (await c.call('session.get', { sessionId: session.id })).session.lastSeq
    if (turn % 200 === 0) console.log(`${lastSeq} entries, ${Math.round((Date.now() - started) / 1000)}s`)
  }
  console.log(`built ${lastSeq} entries in ${Math.round((Date.now() - started) / 1000)}s`)
  return { session, lastSeq }
}
