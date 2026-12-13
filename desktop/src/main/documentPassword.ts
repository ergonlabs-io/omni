import { OmniClient, RpcError, type Transport } from '@ergonlabs/omni-client'

// A PDF's password travels in one call, document.password, and this process makes it.
// The renderer hands the password over the bridge and gets back only words: whether the
// file opened, or the daemon's sentence. Nothing here logs, keeps or writes the
// password, and an answer that somehow quotes it has it taken out before it goes back.

export type UnlockInput = { sessionId: string; hash: string; password: string }

// UnlockAnswer is never an exception: Electron prints a handler's error to stderr.
// `wrong` means the password didn't open it and the ask still waits, so try again.
export type UnlockAnswer = { ok: true } | { ok: false; problem: string; code?: string; wrong?: boolean }

const MAX_PASSWORD = 1024
const HASH = /^sha256:[0-9a-f]{64}$/

// checked is the input if it's the shape document.password takes, and why not otherwise.
// What it says never quotes the password.
export function checked(input: unknown): UnlockInput | string {
  if (!input || typeof input !== 'object') return 'Nothing to send.'
  const { sessionId, hash, password } = input as Record<string, unknown>
  if (typeof sessionId !== 'string' || !sessionId) return 'This isn’t a session.'
  if (typeof hash !== 'string' || !HASH.test(hash)) return 'That file isn’t waiting for a password.'
  if (typeof password !== 'string' || !password) return 'Type the password.'
  if (password.length > MAX_PASSWORD) return 'That’s too long to be a PDF’s password.'
  // Not trimmed: spaces can be part of a password.
  return { sessionId, hash, password }
}

// scrub takes the password out of text, in case anything ever echoes it.
export function scrub(text: string, password: string): string {
  return password ? text.split(password).join('[password]') : text
}

export async function unlock(connect: () => Promise<Transport>, input: unknown, version = '0.0.0'): Promise<UnlockAnswer> {
  const p = checked(input)
  if (typeof p === 'string') return { ok: false, problem: p }
  let client: OmniClient | undefined
  try {
    client = await OmniClient.connect(await connect(), { client: { name: 'omni-desktop-unlock', version } })
    await client.call('document.password', {
      sessionId: p.sessionId,
      hash: p.hash,
      password: p.password,
    })
    return { ok: true }
  } catch (error) {
    const said = error instanceof Error ? error.message : String(error)
    const code = error instanceof RpcError ? error.code : undefined
    return { ok: false, problem: scrub(said, p.password) || 'omni couldn’t try that password.', code, wrong: code === 'wrong_password' }
  } finally {
    client?.close()
  }
}

// passwordFrame says whether a frame the renderer sent on the shared connection is a
// document.password, which only unlock may make. Same shape as keyFrame.
export function passwordFrame(frame: string): number | null | false {
  if (!frame.includes('document.password')) return false
  try {
    const message = JSON.parse(frame) as { id?: unknown; method?: unknown } | { method?: unknown }[]
    if (Array.isArray(message)) return message.some((m) => m?.method === 'document.password') ? null : false
    if (message.method !== 'document.password') return false
    return typeof message.id === 'number' ? message.id : null
  } catch {
    return false
  }
}

export const passwordRefusal = (id: number) =>
  JSON.stringify({ jsonrpc: '2.0', id, error: { code: -32600, message: 'A password goes through the app’s own unlock call, not this connection.', data: { code: 'refused' } } })
