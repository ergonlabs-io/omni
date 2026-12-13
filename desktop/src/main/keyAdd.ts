import { type KeyAddResult, OmniClient, RpcError, type Transport } from '@ergonlabs/omni-client'

// A provider key travels in one call, key.add, and this process makes it. The renderer
// hands the key over the bridge and gets back what the daemon said, which never holds
// one. Nothing here logs, keeps or writes the key, and an answer that somehow quotes it
// has it taken out before it goes back.

// KeyAddInput is what the renderer may send. Projects are omni's project IDs.
export type KeyAddInput = { provider: string; key: string; allProjects?: boolean; projects?: string[] }

// KeyAddAnswer is never an exception: Electron prints a handler's error to stderr, and
// the daemon's words go back as they are, minus the key.
export type KeyAddAnswer = { ok: true; result: KeyAddResult } | { ok: false; problem: string; code?: string }

const MAX_KEY = 4096
const PROVIDER = /^[a-z][a-z0-9_-]{0,63}$/

// checked is the input if it's the shape key.add takes, and why not otherwise. What it
// says never quotes the key.
export function checked(input: unknown): KeyAddInput | string {
  if (!input || typeof input !== 'object') return 'Nothing to add.'
  const { provider, key, allProjects, projects } = input as Record<string, unknown>
  if (typeof provider !== 'string' || !PROVIDER.test(provider)) return 'Choose a provider.'
  if (typeof key !== 'string' || !key.trim()) return 'Type or paste the key.'
  if (key.length > MAX_KEY) return 'That’s too long to be a key.'
  if (allProjects !== undefined && typeof allProjects !== 'boolean') return 'Choose this project or every project.'
  if (projects !== undefined && (!Array.isArray(projects) || projects.some((p) => typeof p !== 'string' || !p))) return 'Choose this project or every project.'
  if (!allProjects && !(projects as string[] | undefined)?.length) return 'Choose this project or every project.'
  return { provider, key: key.trim(), allProjects: allProjects === true ? true : undefined, projects: allProjects ? undefined : (projects as string[]) }
}

// scrub takes the key out of text, in case anything ever echoes it.
export function scrub(text: string, key: string): string {
  return key ? text.split(key).join('[key]') : text
}

export async function addKey(connect: () => Promise<Transport>, input: unknown, version = '0.0.0'): Promise<KeyAddAnswer> {
  const p = checked(input)
  if (typeof p === 'string') return { ok: false, problem: p }
  let client: OmniClient | undefined
  try {
    client = await OmniClient.connect(await connect(), { client: { name: 'omni-desktop-keys', version } })
    const result = await client.call('key.add', { provider: p.provider, key: p.key, allProjects: p.allProjects, projects: p.projects })
    // Only the fields an answer has, so nothing else the daemon sent comes along.
    const answer: KeyAddResult = { key: result.key, first: result.first, budget: result.budget }
    if (JSON.stringify(answer).includes(p.key)) return { ok: false, problem: 'omni’s answer held the key, so this app dropped it. The key may have been added: check the list.' }
    return { ok: true, result: answer }
  } catch (error) {
    const said = error instanceof Error ? error.message : String(error)
    return { ok: false, problem: scrub(said, p.key) || 'omni didn’t add the key.', code: error instanceof RpcError ? error.code : undefined }
  } finally {
    client?.close()
  }
}

// keyFrame says whether a frame the renderer sent on the shared connection is a key.add,
// which only addKey should make. It keeps the app's own code from sending a key there by
// mistake. It is a text check and not a boundary: the daemon trusts the renderer in full,
// and a frame can spell its method so this doesn't see it. The check is cheap for every
// other frame.
export function keyFrame(frame: string): number | null | false {
  if (!frame.includes('key.add')) return false
  try {
    const message = JSON.parse(frame) as { id?: unknown; method?: unknown } | { method?: unknown }[]
    // A batch holding one is dropped whole: the client never sends a batch.
    if (Array.isArray(message)) return message.some((m) => m?.method === 'key.add') ? null : false
    if (message.method !== 'key.add') return false
    return typeof message.id === 'number' ? message.id : null
  } catch {
    return false
  }
}

// refusal answers a key.add the shared connection won't carry, so the call doesn't hang.
export const refusal = (id: number) =>
  JSON.stringify({ jsonrpc: '2.0', id, error: { code: -32600, message: 'A key goes through the app’s own key call, not this connection.', data: { code: 'refused' } } })
