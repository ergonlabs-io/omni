// ask learns what a daemon is and what stopping it would cut off, whatever protocol it
// speaks. The typed client says hello in this app's protocol, which a daemon of another
// protocol refuses; this speaks only what every build answers, the way omni's own
// `omni daemon` does: daemon.version, which needs no hello, then a hello in the
// protocol that daemon named. No Electron here, so it can be tested.
import type { Transport } from '@ergonlabs/omni-client'

export type About = {
  version: string
  protocol: number
  protocols?: { oldest: number; newest: number }
}

type Reply = { id?: number; result?: unknown; error?: { code: number; message: string; data?: { code?: string } } }

export class AskError extends Error {
  constructor(
    message: string,
    readonly code?: string,
  ) {
    super(message)
  }
}

// rpc makes calls on a transport, one answer per id. It reads nothing but answers.
export function rpc(transport: Transport, timeoutMs: number) {
  let next = 1
  const waiting = new Map<number, (r: Reply) => void>()
  transport.onFrame = (frame) => {
    let r: Reply
    try {
      r = JSON.parse(frame) as Reply
    } catch {
      return
    }
    if (typeof r.id === 'number') waiting.get(r.id)?.(r)
  }
  transport.onClose = () => {
    for (const done of waiting.values()) done({ error: { code: 0, message: 'the daemon hung up' } })
  }
  return function call<T>(method: string, params: unknown): Promise<T> {
    const id = next++
    return new Promise<T>((resolve, reject) => {
      const timer = setTimeout(() => {
        waiting.delete(id)
        reject(new AskError(`${method} had no answer in ${timeoutMs / 1000}s`))
      }, timeoutMs)
      waiting.set(id, (r) => {
        clearTimeout(timer)
        waiting.delete(id)
        if (r.error) reject(new AskError(r.error.message, r.error.data?.code))
        else resolve(r.result as T)
      })
      transport.send(JSON.stringify({ jsonrpc: '2.0', id, method, params }))
    })
  }
}

type Call = ReturnType<typeof rpc>

export async function about(call: Call): Promise<About> {
  const v = await call<{ version?: string; protocol?: number; protocols?: { oldest: number; newest: number } }>('daemon.version', {})
  return { version: v.version ?? '', protocol: v.protocol ?? 0, protocols: v.protocols }
}

const LIST_PAGE = 500
const LIST_PAGES = 50

const plural = (n: number, one: string, many: string) => (n === 1 ? `1 ${one}` : `${n} ${many}`)

// busy lists, one line each for a person, what stopping the daemon now would cut off or
// hold. It is omni's rule (internal/daemon/lifecycle.go Busy): a session waiting for an
// answer, a native turn running or waiting for capacity, an unfinished background task,
// an active schedule. An agent in a terminal isn't among them: it carries on without a
// daemon, and the next one finds it. It uses up the connection's one hello.
export async function busy(call: Call, protocol: number, client: { name: string; version: string }): Promise<string[]> {
  await call('daemon.hello', { protocol, client })
  const out: string[] = []
  let cursor: string | undefined
  for (let page = 0; ; page++) {
    if (page >= LIST_PAGES) {
      out.push('more sessions than this app can count')
      break
    }
    const got = await call<{ sessions?: { id: string; name?: string; kind?: string; state?: string }[] | null; nextCursor?: string }>('session.list', { limit: LIST_PAGE, cursor })
    for (const s of got.sessions ?? []) {
      const name = s.name ? `“${s.name}”` : s.id
      if (s.state === 'requires_action') out.push(`session ${name} is waiting for an answer`)
      else if (s.kind === 'native' && (s.state === 'running' || s.state === 'waiting_for_capacity')) out.push(`session ${name} is in the middle of a turn`)
    }
    if (!got.nextCursor) break
    cursor = got.nextCursor
  }
  const tasks = await optional(call<{ tasks?: unknown[] | null }>('task.list', {}))
  const n = tasks?.tasks?.length ?? 0
  if (n > 0) out.push(`${plural(n, 'background task is', 'background tasks are')} unfinished`)
  const schedules = await optional(call<{ schedules?: { state?: string }[] | null }>('schedule.list', {}))
  const active = (schedules?.schedules ?? []).filter((s) => s.state === 'active').length
  if (active > 0) out.push(`${plural(active, 'schedule is', 'schedules are')} active, and a restart holds each until you resume it`)
  return out
}

// An older daemon may not have the method. Anything else is an answer nobody can read.
async function optional<T>(p: Promise<T>): Promise<T | undefined> {
  try {
    return await p
  } catch (error) {
    if (error instanceof AskError && error.code === 'method_not_found') return undefined
    throw error
  }
}
