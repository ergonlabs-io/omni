// What the window may send the daemon on its shared connection. The daemon takes this
// connection as the local owner, so a page that ran a script of someone else's could
// otherwise call anything the daemon offers. This process passes only the calls the
// window's own code makes, each read the way the daemon will read it, and a few of
// those only once the person has said yes in a dialog of this process's own.

// METHODS are the calls the window makes: those in the renderer's code and those its
// client library makes for it (subscribing, watching, artifacts). A call the window
// starts making has to be added here, and to the test that lists them.
export const METHODS: ReadonlySet<string> = new Set([
  'agent.link',
  'agent.status',
  'approval.decide',
  'artifact.begin',
  'artifact.check',
  'artifact.discard',
  'artifact.finish',
  'artifact.write',
  'browser.back',
  'browser.closeTab',
  'browser.forward',
  'browser.handBack',
  'browser.input',
  'browser.navigate',
  'browser.open',
  'browser.popOut',
  'browser.reload',
  'browser.resize',
  'browser.selectTab',
  'browser.signIns',
  'browser.signOut',
  'browser.takeover',
  'browser.unwatch',
  'browser.watch',
  'budget.setDayCap',
  'daemon.hello',
  'daemon.setModel',
  'daemon.settings',
  'daemon.status',
  'daemon.unwatch',
  'daemon.watch',
  'document.pages',
  'document.passwordAsks',
  'gateway.list',
  'gateway.refresh',
  'gateway.remove',
  'gateway.save',
  'gateway.select',
  'gateway.test',
  'key.list',
  'key.remove',
  'key.scope',
  'mcpAuth.begin',
  'mcpAuth.cancel',
  'mcpAuth.list',
  'mcpAuth.open',
  'mcpAuth.signOut',
  'mcpAuth.status',
  'model.list',
  'model.refresh',
  'project.clearBrowser',
  'project.config.get',
  'project.config.history',
  'project.config.replace',
  'project.config.set',
  'project.config.unset',
  'project.list',
  'project.resolve',
  'schedule.create',
  'schedule.delete',
  'schedule.list',
  'schedule.update',
  'session.create',
  'session.interrupt',
  'session.killWriter',
  'session.models',
  'session.read',
  'session.readCapture',
  'session.resolve',
  'session.resume',
  'session.revert',
  'session.search',
  'session.setModel',
  'session.stop',
  'session.submit',
  'session.subscribe',
  'session.unsubscribe',
])

// LOOSENING are the project settings writes whose confirm says yes to what they loosen.
export const LOOSENING: ReadonlySet<string> = new Set(['project.config.set', 'project.config.unset', 'project.config.replace'])

// A call this process won't pass, with its own words for the few the window has a
// separate way to make.
const ELSEWHERE: Record<string, string> = {
  'key.add': 'A key goes through the app’s own key call, not this connection.',
  'gateway.setKey': 'A key goes through the app’s own key call, not this connection.',
  'document.password': 'A password goes through the app’s own unlock call, not this connection.',
}
const PERSON = /^approval\.(authenticate|confirm|challenge|renounceapp)$/i
const NOT_HERE = 'The app doesn’t pass this call on.'

export type Call = { id: number | undefined; method: string; params: Record<string, unknown> | undefined }

// Screened is what to do with one frame: pass it on as written here, refuse it (with
// an id, answered; without, dropped), or ask the person first.
export type Screened =
  | { pass: string; call: Call }
  | { refuse: number | null; message: string }
  | { ask: 'gateway' | 'loosen' | 'press'; call: Call }

const TOP = new Set(['jsonrpc', 'id', 'method', 'params'])

// screen reads a frame the window sent. It parses first and decides on what it parsed,
// never on the text: a method spelled with an escape is the same method. What passes
// on is written again from what was read, so the daemon reads exactly what was
// checked. The daemon's decoder matches keys without regard to case, and takes the
// last of two that match, so a frame whose keys could be read two ways is refused:
// only the four a request has, spelled as written here, at the top, and no two keys
// in params that differ only in case.
export function screen(frame: string): Screened {
  let message: unknown
  try {
    message = JSON.parse(frame)
  } catch {
    return { refuse: null, message: NOT_HERE }
  }
  // The client never sends a batch.
  if (!message || typeof message !== 'object' || Array.isArray(message)) return { refuse: null, message: NOT_HERE }
  const m = message as Record<string, unknown>
  const id = typeof m.id === 'number' && Number.isSafeInteger(m.id) ? m.id : undefined
  const answer = id ?? null
  if (Object.keys(m).some((k) => !TOP.has(k)) || ('id' in m && id === undefined)) return { refuse: answer, message: NOT_HERE }
  if (m.jsonrpc !== '2.0' || typeof m.method !== 'string') return { refuse: answer, message: NOT_HERE }
  const method = m.method
  let params: Record<string, unknown> | undefined
  if (m.params !== undefined) {
    if (!m.params || typeof m.params !== 'object' || Array.isArray(m.params)) return { refuse: answer, message: NOT_HERE }
    params = m.params as Record<string, unknown>
    const seen = new Set<string>()
    for (const k of Object.keys(params)) {
      const folded = fold(k)
      if (seen.has(folded)) return { refuse: answer, message: NOT_HERE }
      seen.add(folded)
    }
  }
  if (!METHODS.has(method)) {
    if (PERSON.test(method)) return { refuse: answer, message: 'A person’s yes goes through the app’s own approval, not this connection.' }
    return { refuse: answer, message: ELSEWHERE[method] ?? NOT_HERE }
  }
  const call: Call = { id, method, params }
  if (method === 'gateway.save') return { ask: 'gateway', call }
  if (method === 'approval.decide' && !noOnly(params)) return { ask: 'press', call }
  if (LOOSENING.has(method) && field(params, 'confirm') !== undefined && field(params, 'confirm') !== false) return { ask: 'loosen', call }
  return { pass: write(call), call }
}

// noOnly says an approval.decide says no and nothing more: no policy changed, no
// question answered. Anything else is a yes, which goes on only just after a press.
function noOnly(params: Record<string, unknown> | undefined): boolean {
  const decision = field(params, 'decision')
  if (decision !== 'reject_once' && decision !== 'reject_always') return false
  return field(params, 'amendPolicy') == null && field(params, 'response') == null
}

// write is a call as this process sends it.
export const write = (call: Call): string =>
  JSON.stringify(call.id === undefined ? { jsonrpc: '2.0', method: call.method, params: call.params } : { jsonrpc: '2.0', id: call.id, method: call.method, params: call.params })

// fold is a key as the daemon's decoder compares it: without case, Unicode's simple
// folding included, under which the Kelvin sign is k and the long s is s.
export const fold = (key: string) => key.replace(/\u212a/gi, 'k').replace(/\u017f/g, 's').toLowerCase()

// field is a param's value, its name matched without case as the daemon matches it.
// screen has already refused params with two such names.
export function field(params: Record<string, unknown> | undefined, name: string): unknown {
  if (!params) return undefined
  const key = Object.keys(params).find((k) => fold(k) === fold(name))
  return key === undefined ? undefined : params[key]
}

// helperOf is the program a gateway would run for its key, as the daemon would be
// told it, or undefined when it names none. A credential of "helper" with no program
// still counts: whatever the daemon makes of it, the person is asked.
export function helperOf(params: Record<string, unknown> | undefined): string[] | undefined {
  const helper = field(params, 'helper')
  const credential = field(params, 'credential')
  const named = Array.isArray(helper) ? helper.map((w) => (typeof w === 'string' ? w : JSON.stringify(w))) : helper == null ? [] : [JSON.stringify(helper)]
  if (named.length > 0) return named
  if (typeof credential === 'string' && credential.toLowerCase().trim() === 'helper') return []
  return undefined
}

// refusalFor answers a call this process won't pass, so it doesn't hang.
export const refusalFor = (id: number, message: string, code = 'refused') =>
  JSON.stringify({ jsonrpc: '2.0', id, error: { code: -32600, message, data: { code } } })

// HIDDEN are characters that don't show, or that change the direction of what follows.
const HIDDEN = /[\u0000-\u001f\u007f-\u009f\p{Cf}\p{Default_Ignorable_Code_Point}\u2028\u2029]/gu

// quoted is a word as a dialog shows it: in quotes, with anything hidden spelled out,
// and cut past a length, saying how much was cut.
export function quoted(word: string, max = 400): string {
  const shown = word.replace(HIDDEN, (ch) => `[U+${(ch.codePointAt(0) as number).toString(16).toUpperCase().padStart(4, '0')}]`)
  if (shown.length <= max) return `“${shown}”`
  return `“${shown.slice(0, max)}” and ${shown.length - max} more characters`
}
