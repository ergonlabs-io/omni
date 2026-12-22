import { OmniClient, RpcError, type Transport } from '@ergonlabs/omni-client'

// A yes the daemon takes only from the person: one in a session that has read something
// from outside (tainted), or one a step says only a person can give. A terminal of the
// person's own gives it with `omni approve`. In the app it goes like this:
//
//   - The window asks over one narrow call, approvals:decide, naming a session, an
//     approval and an answer, and only just after the person clicked or typed in it
//     (daemon.ts). Each connection that carries the window's frames starts with
//     approval.renounceApp, so the daemon won't take this kind of yes on it, and this
//     process won't pass the page's approval.authenticate* or approval.confirm on
//     (frames.ts, which passes only the calls the window makes), as a second line.
//   - This process reads the approval from the daemon, on a connection of its own, and
//     asks the daemon to confirm it (approval.confirm), naming the request by the digest
//     the daemon gave for it. When the press was on that approval's button, as this
//     process fixed it when the system delivered the press (daemon.ts), it says the
//     person pressed, with a challenge the daemon gave this connection just before for
//     that approval and that answer alone.
//   - For a browser step, the daemon takes that press as the person's yes, but only from
//     omni's own signed app: it checks the code signature of the process at the other
//     end of the socket (Developer ID, omni's team, this bundle, launched plainly, no
//     debugger), and that the same process holds a window connection. Anything that
//     can't prove that, an unsigned or development build included, gets the dialog.
//   - Otherwise the daemon asks the person itself, in a system dialog of its own that
//     shows the request in omni's words, and says yes only if they choose Allow there,
//     only for that exact request. Nothing here, or in the window, can answer that
//     dialog, and nothing here holds anything that could say yes without it.
//
// A yes in a clean session is still one click, and a no never asks.

// ApproveInput is what the window may send.
// message rides only with a no, which never comes this way: checked drops it.
export type ApproveInput = { sessionId: string; approvalId: string; decision: string; clientMsgId: string; response?: unknown; message?: string }

// ApproveAnswer is never an exception: Electron prints a handler's error to stderr.
// retryAfterMs is how long the daemon won't ask the person after a no (its asks_paused
// refusals), for the card to say so and keep its Allow off until then.
export type ApproveAnswer = { ok: true } | { ok: false; problem: string; cancelled?: boolean; code?: string; retryAfterMs?: number }

export type ApproveDeps = {
  connect(): Promise<Transport>
  version: string
}

const ID = /^[A-Za-z0-9_.:-]{1,200}$/

// checked is the input if it is a yes this call makes, and why not otherwise.
export function checked(input: unknown): ApproveInput | string {
  if (!input || typeof input !== 'object') return 'Nothing to answer.'
  const { sessionId, approvalId, decision, clientMsgId, response } = input as Record<string, unknown>
  if (typeof sessionId !== 'string' || !ID.test(sessionId)) return 'No such session.'
  if (typeof approvalId !== 'string' || !ID.test(approvalId)) return 'No such approval.'
  if (typeof clientMsgId !== 'string' || !ID.test(clientMsgId)) return 'No message ID.'
  // A no needs no person, and goes the usual way.
  if (typeof decision !== 'string' || !decision.startsWith('allow')) return 'Only a yes goes this way.'
  return { sessionId, approvalId, decision, clientMsgId, response }
}

// CONFIRM_WAIT is how long this waits for the person to answer the daemon's dialog,
// which gives up after two minutes.
const CONFIRM_WAIT = 150_000

// pressed says the press was on this approval's button with this answer, as daemon.ts
// bound it. Without it the daemon asks the person in its dialog, whatever it trusts.
export async function approve(deps: ApproveDeps, input: unknown, pressed = false): Promise<ApproveAnswer> {
  const p = checked(input)
  if (typeof p === 'string') return { ok: false, problem: p }
  let client: OmniClient | undefined
  try {
    client = await OmniClient.connect(await deps.connect(), { client: { name: 'omni-desktop-approve', version: deps.version } })
    // The challenge ties this connection's yes to this process as it is now, and to the
    // one approval and answer pressed. A daemon that doesn't know it asks the person,
    // as before.
    const challenge = !pressed
      ? undefined
      : await client.call('approval.challenge', { sessionId: p.sessionId, approvalId: p.approvalId, decision: p.decision as never }).then(
      (r) => r.challenge,
      (error: unknown) => {
        if (error instanceof RpcError && (error.rpcCode === -32601 || error.code === 'method_not_found')) return undefined
        throw error
      },
    )
    const { approvals } = await client.call('approval.list', { sessionId: p.sessionId })
    const waiting = (approvals ?? []).find((a) => a.request.approvalId === p.approvalId)
    if (!waiting) return { ok: false, problem: 'That approval is no longer waiting.' }
    if (!(waiting.request.options ?? []).includes(p.decision as never)) return { ok: false, problem: 'That isn’t one of this approval’s answers.' }
    await client.call(
      'approval.confirm',
      {
        sessionId: p.sessionId,
        approvalId: p.approvalId,
        clientMsgId: p.clientMsgId,
        decision: p.decision,
        requestDigest: waiting.digest,
        response: p.response as never,
        ...(challenge ? { pressed: true, challenge } : {}),
      },
      { timeoutMs: CONFIRM_WAIT },
    )
    return { ok: true }
  } catch (error) {
    const said = error instanceof Error ? error.message : String(error)
    const code = error instanceof RpcError ? error.code : undefined
    const wait = pausedFor(error)
    const paused = wait ? { retryAfterMs: wait } : {}
    // The person chose Don't Allow: that is an answer, not a problem to show.
    if (code === 'not_permitted' && /didn.t allow it/.test(said)) return { ok: false, problem: said, cancelled: true, ...paused }
    return { ok: false, problem: said || 'omni didn’t take the answer.', code, ...paused }
  } finally {
    client?.close()
  }
}

// pausedFor is how long the daemon said it won't ask the person, when it refused for
// that: only ever its own wait, which nothing here can shorten.
function pausedFor(error: unknown): number | undefined {
  if (!(error instanceof RpcError) || error.code !== 'not_permitted' || error.data?.reasonCode !== 'asks_paused') return undefined
  const ms = error.data.retryAfterMs
  return typeof ms === 'number' && Number.isFinite(ms) && ms > 0 ? Math.min(ms, 24 * 3600_000) : undefined
}

// RENOUNCE is the first frame on every connection that carries the window's frames: the
// daemon won't have the person asked for a yes on that connection, whatever the page
// sends.
export const RENOUNCE = JSON.stringify({ jsonrpc: '2.0', method: 'approval.renounceApp' })

