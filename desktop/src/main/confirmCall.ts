import { OmniClient, RpcError, type Transport } from '@ergonlabs/omni-client'
import { type Call, field, fold, helperOf, quoted, refusalFor, write } from './frames'

// The calls the window makes that give more than they show: a gateway save that
// sends prompts somewhere new, or runs a program for its key as the person and
// outside any session's sandbox; and a project settings change that loosens what
// sessions may do. The window asks the person in its own words first, but the window
// is a page that shows agent text, so this process asks again in a dialog of its
// own, just after a real press, and the call goes on only with that yes.

// Ask puts up this process's own dialog, and is true only when the person said yes.
export type Ask = (message: string, detail: string, yes: string) => Promise<boolean>

export type Outcome = { send: string } | { reply: string } | { drop: true }

const answer = (id: number | undefined, out: { result: unknown } | { error: object }): Outcome =>
  id === undefined ? { drop: true } : { reply: JSON.stringify({ jsonrpc: '2.0', id, ...out }) }
const refused = (id: number | undefined, message: string, code = 'refused'): Outcome => (id === undefined ? { drop: true } : { reply: refusalFor(id, message, code) })

export const GATEWAY_NOTE = {
  message: 'Send your sessions’ prompts through this gateway?',
  detail: (name: string, url: string, program: string[] | undefined, route: string[] = []) =>
    `Once it is chosen, everything a session sends a model, your files’ contents included, goes to:\n\n${quoted(url)}\n\nas the gateway ${quoted(name, 100)}.` +
    (route.length ? `\n\n${route.join('\n')}` : '') +
    (program === undefined
      ? ''
      : `\n\nomni would also run this on your Mac whenever the gateway needs its key, as you and outside any session’s sandbox:\n\n${program.length ? program.map((w) => quoted(w)).join(' ') : '(no program named)'}`) +
    '\n\nAllow it only if you set this gateway up yourself.',
  yes: 'Allow',
}

type Listed = { name?: unknown; url?: unknown; apiStyle?: unknown; authScheme?: unknown; credential?: unknown; headers?: unknown; editable?: unknown }

const text = (v: unknown) => (typeof v === 'string' ? v : v == null ? '' : JSON.stringify(v))
const lines = (v: unknown) => (Array.isArray(v) ? v.map(text).sort() : v == null ? [] : [text(v)])

// routeOf is what else a save says about where prompts go, for the dialog: a header
// can send them on elsewhere, so each is shown as it is.
export function routeOf(params: Record<string, unknown> | undefined): string[] {
  const out: string[] = []
  const style = text(field(params, 'apiStyle'))
  const auth = text(field(params, 'authScheme'))
  if (style) out.push(`API style: ${quoted(style, 100)}`)
  if (auth) out.push(`Sign-in: ${quoted(auth, 100)}`)
  const headers = lines(field(params, 'headers'))
  for (const h of headers.slice(0, 20)) out.push(`Header sent with every request: ${quoted(h, 300)}`)
  if (headers.length > 20) out.push(`…and ${headers.length - 20} more headers, not listed here.`)
  return out
}

// sameRoute says a save leaves a listed gateway where it was: the same address as
// written, the same style, auth and routing headers, and the same way to its key. A
// header can send a proxy gateway's prompts on elsewhere, so any change there asks.
export function sameRoute(params: Record<string, unknown> | undefined, g: Listed | undefined): boolean {
  if (!g || g.editable === false) return false
  if (helperOf(params) !== undefined) return false
  if (text(field(params, 'url')) !== text(g.url)) return false
  if (text(field(params, 'apiStyle')) !== text(g.apiStyle)) return false
  if (text(field(params, 'authScheme')) !== text(g.authScheme)) return false
  const credential = field(params, 'credential')
  if (credential != null && text(credential) !== text(g.credential)) return false
  return JSON.stringify(lines(field(params, 'headers'))) === JSON.stringify(lines(g.headers))
}

// confirmGateway passes a gateway save that changes nothing about where prompts go,
// and asks about any other first: a new gateway, a new address, style, auth, header or
// key, or a program. What the gateway is now is the daemon's word, on this process's
// own connection, never the page's.
export async function confirmGateway(deps: { connect: () => Promise<Transport>; version: string; ask: Ask }, call: Call, pressed: () => boolean): Promise<Outcome> {
  const name = text(field(call.params, 'name'))
  let listed: Listed[]
  let client: OmniClient | undefined
  try {
    client = await OmniClient.connect(await deps.connect(), { client: { name: 'omni-desktop-gateways', version: deps.version } })
    listed = ((await client.call('gateway.list', {} as never)) as { gateways?: Listed[] }).gateways ?? []
  } catch (error) {
    return refused(call.id, `omni didn’t save the gateway: ${error instanceof Error ? error.message : String(error)}`, 'unavailable')
  } finally {
    client?.close()
  }
  if (sameRoute(call.params, listed.find((g) => g.name === name))) return { send: write(call) }
  if (!pressed()) return refused(call.id, 'Press Save to set up a gateway.')
  if (!(await deps.ask(GATEWAY_NOTE.message, GATEWAY_NOTE.detail(name, text(field(call.params, 'url')), helperOf(call.params), routeOf(call.params)), GATEWAY_NOTE.yes))) {
    return refused(call.id, 'The gateway wasn’t saved.', 'not_confirmed')
  }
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
