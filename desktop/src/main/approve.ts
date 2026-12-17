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
//     (personFrame), as a second line.
//   - This process reads the approval from the daemon, on a connection of its own, and
//     asks the daemon to confirm it (approval.confirm), naming the request by the digest
//     the daemon gave for it, and saying the person pressed in the window, with a
//     challenge the daemon gave this connection just before.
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
export type ApproveAnswer = { ok: true } | { ok: false; problem: string; cancelled?: boolean; code?: string }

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

export async function approve(deps: ApproveDeps, input: unknown): Promise<ApproveAnswer> {
  const p = checked(input)
  if (typeof p === 'string') return { ok: false, problem: p }
  let client: OmniClient | undefined
  try {
    client = await OmniClient.connect(await deps.connect(), { client: { name: 'omni-desktop-approve', version: deps.version } })
    // The challenge ties this connection's yes to this process as it is now. A daemon
    // that doesn't know it asks the person, as before.
    const challenge = await client.call('approval.challenge', {}).then(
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
    // The person chose Don't Allow: that is an answer, not a problem to show.
    if (code === 'not_permitted' && /didn.t allow it/.test(said)) return { ok: false, problem: said, cancelled: true }
    return { ok: false, problem: said || 'omni didn’t take the answer.', code }
  } finally {
    client?.close()
  }
}

// RENOUNCE is the first frame on every connection that carries the window's frames: the
// daemon won't have the person asked for a yes on that connection, whatever the page
// sends.
export const RENOUNCE = JSON.stringify({ jsonrpc: '2.0', method: 'approval.renounceApp' })

// personFrame says whether a frame from the window asks for a person's token, for the
// daemon to ask the person, or for the challenge a press is confirmed with, which only
// this process should: its id to refuse, null to
// drop it unanswered, false to pass it on. It looks at the parsed message, method names compared without case as the
// daemon's decoder matches keys, and a frame it can't read is dropped. The daemon's
// renounce is the line; this is a second one.
export function personFrame(frame: string): number | null | false {
  if (!/authenticate|confirm|challenge/i.test(frame) && !/\\u/i.test(frame)) return false
  let message: unknown
  try {
    message = JSON.parse(frame)
  } catch {
    return null
  }
  const asks = (m: unknown) =>
    !!m &&
    typeof m === 'object' &&
    Object.entries(m as Record<string, unknown>).some(([k, v]) => k.toLowerCase() === 'method' && typeof v === 'string' && /^approval\.(authenticate|confirm|challenge)/i.test(v))
  if (Array.isArray(message)) return message.some(asks) ? null : false
  if (!asks(message)) return false
  const id = (message as { id?: unknown }).id
  return typeof id === 'number' ? id : null
}

// personRefusal answers one, so the call doesn't hang.
export const personRefusal = (id: number) =>
  JSON.stringify({ jsonrpc: '2.0', id, error: { code: -32600, message: 'A person’s yes goes through the app’s own approval, not this connection.', data: { code: 'refused' } } })
