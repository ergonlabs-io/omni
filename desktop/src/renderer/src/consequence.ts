import type { Capture, Consequence, ReadCaptureResult } from '@ergonlabs/omni-client'

// A browser step's approval says what it does in omni's words, and its exact values as
// the log keeps them: an address without its query or fragment, a typed text only as
// its length. The whole of them is kept for the person as a capture, which the
// request's consequence names (Detail) and only the person's own clients can read.
// The data a navigation carries out is in its query, so the card reads the capture
// and shows the whole address. A typed text is shown whole too, as omni's own dialog
// shows it, except on a sign-in, a payment or the like.

// How much of each end of a long whole address the card shows, in characters, as
// `omni approve` does. Data can sit anywhere in a query, padded out to push it past a
// bound, so the cut is in the middle, said, and the rest a click away.
export const WHOLE_ENDS = 1000

// An address as it was kept, and how many characters it has.
export type WholeAddress = { whole: string; total: number }

// A typed text as it was kept, under its label: typed, or typed_before.
export type WholeTyped = { label: string; value: string }

export type WholeAddresses =
  | { state: 'reading' }
  | { state: 'shown'; addresses: WholeAddress[]; typed?: WholeTyped[] }
  | { state: 'gone' }
  | { state: 'failed'; why: string }
  | { state: 'mismatch' }

// WholeState is the card's: 'none' when the step goes to no address, and
// 'unavailable' when it does but this client has no way to read the whole one.
export type WholeState = WholeAddresses | { state: 'none' } | { state: 'unavailable' }

// ReadCapture reads a capture a session's log names; session is the one that kept it.
export type ReadCapture = (sha256: string, session: string) => Promise<ReadCaptureResult>

// expectsAddress says the step goes to an address, which the log shows cut.
export const expectsAddress = (c: Consequence | null | undefined): boolean => (c?.values ?? []).some((v) => v.label === 'address')

// withheldTyped says a value is a typed text the log keeps only as its length.
export const withheldTyped = (v: { label: string; value: string }): boolean =>
  (v.label === 'typed' || v.label === 'typed_before') && v.value.startsWith('[typed text withheld: ') && v.value.endsWith(' characters]')

// TYPED_SHOWN are the classes of step whose question shows what is typed whole, as
// omni's own dialog does: a page has it as it is typed, so the person sees what goes.
// A sign-in, a payment and the like keep it withheld on the card, and so does a step
// that carries a saved password, card or code.
const TYPED_SHOWN = new Set(['read', 'navigate', 'dismiss', 'press', 'type', 'download', 'submit'])

// expectsTyped is how many typed texts the card reads whole for a step: those the log
// withholds, for a step whose class shows them.
export function expectsTyped(c: Consequence | null | undefined, action: { class: string; flow: string } | null | undefined): number {
  if (!action || !TYPED_SHOWN.has(action.class) || action.flow === 'credential') return 0
  return (c?.values ?? []).filter(withheldTyped).length
}

// A capture's bytes come as base64, and the values are UTF-8 JSON.
export const decode = (data: string): string => new TextDecoder().decode(Uint8Array.from(atob(data), (c) => c.charCodeAt(0)))

// wholeAddresses is the addresses a step's capture keeps. Anything else in it, typed
// text included, is left out. It throws on bytes that aren't the values omni keeps,
// or that hold no address.
export function wholeAddresses(data: string): WholeAddress[] {
  const out = keptValues(data)
    .filter((v) => v.label === 'address')
    .map((v) => ({ whole: v.value, total: Array.from(v.value).length }))
  if (out.length === 0) throw new Error('what is kept holds no address')
  return out
}

function keptValues(data: string): { label: string; value: string }[] {
  const kept: unknown = JSON.parse(decode(data))
  const values = (kept as { values?: unknown } | null)?.values
  if (!Array.isArray(values)) throw new Error('what is kept isn’t omni’s list of values')
  return values.filter((v): v is { label: string; value: string } => typeof v?.label === 'string' && typeof v.value === 'string')
}

// wholeTyped is the typed texts a step's capture keeps, in order. It throws unless
// there are exactly as many as the question withholds, so none is shown against the
// wrong line.
export function wholeTyped(data: string, want: number, labels?: string[]): WholeTyped[] {
  const out = keptValues(data)
    .filter((v) => v.label === 'typed' || v.label === 'typed_before')
    .map((v) => ({ label: v.label, value: v.value }))
  if (out.length !== want || (labels && out.some((v, i) => v.label !== labels[i]))) throw new Mismatch()
  return out
}

// Mismatch is a capture whose typed texts aren't the ones the request withholds, line
// for line. It is not a capture that is merely gone: nothing about it can be allowed.
export class Mismatch extends Error {
  constructor() {
    super('what is kept doesn’t match the request')
  }
}

// Want is what the card reads of a capture: the whole addresses, and how many typed
// texts (none for a step whose class keeps them withheld).
export type Want = { address: boolean; typed: number; labels?: string[] }

// ends is an address's start and end, by character so a cut never splits one, and
// how many characters between them are left out; none when it is short enough.
export function ends(a: WholeAddress): { start: string; end: string; between: number } | undefined {
  if (a.total <= 2 * WHOLE_ENDS) return undefined
  const chars = Array.from(a.whole)
  return { start: chars.slice(0, WHOLE_ENDS).join(''), end: chars.slice(-WHOLE_ENDS).join(''), between: a.total - 2 * WHOLE_ENDS }
}

// readWholeAddresses reads a consequence's capture and says what came of it.
export async function readWholeAddresses(read: ReadCapture, detail: Pick<Capture, 'sha256' | 'session'>, want: Want = { address: true, typed: 0 }): Promise<WholeAddresses> {
  if (!detail.session) return { state: 'failed', why: 'the approval names no session that keeps it' }
  try {
    const got = await read(detail.sha256, detail.session)
    if (got.gone) return { state: 'gone' }
    if (!got.data) return { state: 'failed', why: 'nothing was kept' }
    const addresses = want.address ? wholeAddresses(got.data) : []
    return want.typed > 0 ? { state: 'shown', addresses, typed: wholeTyped(got.data, want.typed, want.labels) } : { state: 'shown', addresses }
  } catch (e) {
    if (e instanceof Mismatch) return { state: 'mismatch' }
    return { state: 'failed', why: e instanceof Error ? e.message : String(e) }
  }
}

// followWholeAddress reads a capture for the card: it says it is reading, then what
// came of it, unless the returned stop is called first, as when the card is gone or
// the approval has changed. A late answer for an earlier one is dropped.
export function followWholeAddress(read: ReadCapture, detail: Pick<Capture, 'sha256' | 'session'>, set: (found: WholeAddresses) => void, want?: Want): () => void {
  let current = true
  set({ state: 'reading' })
  void readWholeAddresses(read, detail, want).then((found) => {
    if (current) set(found)
  })
  return () => {
    current = false
  }
}

// allowGate is how the card offers a yes: 'open' as usual, 'wait' while the whole
// address is being read, and 'blind' when it can't be shown, where a yes says it is
// given without seeing it, and 'closed' when what omni kept doesn't match the request,
// where no yes is offered. A no is never held back.
export function allowGate(whole: WholeState): 'open' | 'wait' | 'blind' | 'closed' {
  switch (whole.state) {
    case 'none':
    case 'shown':
      return 'open'
    case 'reading':
      return 'wait'
    case 'mismatch':
      return 'closed'
    default:
      return 'blind'
  }
}

// How the card labels a consequence's values, as the CLI does.
export const valueLabel = (label: string): string =>
  ({ address: 'Address', typed: 'Types', typed_before: 'Typed on this site before, which this may send', control: 'The page calls it', saved_as: 'Saved in the task’s folder (omni adds the file type) as' })[label] ?? 'Value'
