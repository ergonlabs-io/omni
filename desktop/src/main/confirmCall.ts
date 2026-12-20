import { OmniClient, RpcError, type Transport } from '@ergonlabs/omni-client'
import { type Call, field, fold, helperOf, quoted, refusalFor, write } from './frames'

// The two calls the window makes that give more than they show: a gateway that runs a
// program for its key, which runs as the person outside any session's sandbox, and a
// project settings change that loosens what sessions may do. The window asks the
// person in its own words first, but the window is a page that shows agent text, so
// this process asks again in a dialog of its own, just after a real press, and the
// call goes on only with that yes.

// Ask puts up this process's own dialog, and is true only when the person said yes.
export type Ask = (message: string, detail: string, yes: string) => Promise<boolean>

export type Outcome = { send: string } | { reply: string } | { drop: true }

const answer = (id: number | undefined, out: { result: unknown } | { error: object }): Outcome =>
  id === undefined ? { drop: true } : { reply: JSON.stringify({ jsonrpc: '2.0', id, ...out }) }
const refused = (id: number | undefined, message: string, code = 'refused'): Outcome => (id === undefined ? { drop: true } : { reply: refusalFor(id, message, code) })

export const HELPER_NOTE = {
  message: 'Let this gateway run a program for its key?',
  detail: (program: string[]) =>
    `omni would run this on your Mac whenever the gateway needs its key, as you and outside any session’s sandbox:\n\n${program.length ? program.map((w) => quoted(w)).join(' ') : '(no program named)'}\n\nAllow it only if you set this gateway up yourself.`,
  yes: 'Allow',
}

// confirmHelper asks before a gateway.save that names a program goes on.
export async function confirmHelper(call: Call, pressed: boolean, ask: Ask): Promise<Outcome> {
  if (!pressed) return refused(call.id, 'Press Save to set up a gateway that runs a program.')
  const program = helperOf(call.params) ?? []
  if (!(await ask(HELPER_NOTE.message, HELPER_NOTE.detail(program), HELPER_NOTE.yes))) return refused(call.id, 'The gateway wasn’t saved.', 'not_confirmed')
  return { send: write(call) }
}

export const LOOSEN_NOTE = {
  message: 'Give sessions in this project more than they had?',
  detail: (lines: string[]) => `This change loosens what sessions in the project may do:\n\n${lines.join('\n')}\n\nAllow it only if you meant to.`,
  yes: 'Allow',
}

type Loosening = { path?: unknown; from?: unknown; to?: unknown }

// confirmLoosening makes a project settings write that says yes to what it loosens.
// It makes the write itself, on a connection of its own: first without the yes, which
// the daemon answers by doing it, when it loosens nothing, or by naming what it
// loosens. Those are put to the person, and only with their yes is the write sent
// again with confirm, at the same settings revision, so the change they read is the
// one made.
export async function confirmLoosening(deps: { connect: () => Promise<Transport>; version: string; ask: Ask }, call: Call, pressed: boolean): Promise<Outcome> {
  const rev = field(call.params, 'ifRev')
  if (typeof rev !== 'number') return refused(call.id, 'A change that loosens a project’s settings names the revision it was made on.')
  const params: Record<string, unknown> = {}
  for (const [k, v] of Object.entries(call.params ?? {})) if (fold(k) !== 'confirm') params[k] = v
  let client: OmniClient | undefined
  try {
    client = await OmniClient.connect(await deps.connect(), { client: { name: 'omni-desktop-settings', version: deps.version } })
    const method = call.method as 'project.config.set'
    try {
      return answer(call.id, { result: await client.call(method, { ...params, confirm: false } as never) })
    } catch (error) {
      if (!(error instanceof RpcError) || error.code !== 'confirmation_required') throw error
      const all = (error.data as { loosened?: Loosening[] } | undefined)?.loosened ?? []
      if (!pressed) return refused(call.id, 'Press the button that confirms the change to make it.')
      // The yes covers every one, so a list cut short says how many it left out.
      const lines = all.slice(0, 50).map((l) => `${quoted(String(l.path ?? ''), 200)}: ${quoted(String(l.from ?? ''), 200)} → ${quoted(String(l.to ?? ''), 200)}`)
      if (all.length > 50) lines.push(`…and ${all.length - 50} more settings loosened, not listed here.`)
      if (!(await deps.ask(LOOSEN_NOTE.message, LOOSEN_NOTE.detail(lines.length ? lines : [error.message]), LOOSEN_NOTE.yes))) {
        return refused(call.id, 'Nothing was changed.', 'not_confirmed')
      }
      return answer(call.id, { result: await client.call(method, { ...params, confirm: true } as never) })
    }
  } catch (error) {
    if (error instanceof RpcError) return answer(call.id, { error: { code: error.rpcCode, message: error.message, data: error.data } })
    return refused(call.id, `omni didn’t make the change: ${error instanceof Error ? error.message : String(error)}`, 'unavailable')
  } finally {
    client?.close()
  }
}
