import { type Conflict, type OmniClient, type Outcome, RpcError } from '@ergonlabs/omni-client'

// Putting back what a turn did, over the daemon's revert (session.revert). A turn's
// files go back to how they were before it; a file the turn moved goes back where it
// was; a file the turn made goes to the Trash.
// The daemon decides everything: what changed since and so stays, what would be
// overwritten and so stops it, and what no checkpoint holds. This only asks and says.

// What to put back: what one turn changed, or one file of it.
export type PutBackTarget = { turn: string; path?: string }

export type PutBackApi = {
  // What would happen, changing nothing.
  preview(t: PutBackTarget): Promise<Outcome>
  // Does it. force goes ahead over files changed since, keeping a copy of them first.
  run(t: PutBackTarget, force: boolean): Promise<Outcome>
  // Undoes a put back, by the checkpoint its outcome named.
  undo(checkpoint: string): Promise<Outcome>
}

const newKey = () => crypto.randomUUID()

// sentence is sentence.ts's rule, here so that this file imports nothing of the app's
// and the contract script can load it under Node: a daemon's message starts with a
// capital, unless it starts with omni or a file's name.
const sentence = (text: string): string => {
  const first = text.split(/\s/, 1)[0] ?? ''
  return first.startsWith('omni') || /[./\\]/.test(first) ? text : (text[0]?.toUpperCase() ?? '') + text.slice(1)
}

// putBackApi is one session's put back over the daemon's own method.
export function putBackApi(client: OmniClient, sessionId: string): PutBackApi {
  const params = (t: PutBackTarget) => ({ sessionId, undoTurn: t.turn, ...(t.path ? { paths: [t.path] } : {}) })
  return {
    preview: (t) => client.call('session.revert', { ...params(t), dryRun: true }),
    run: (t, force) => client.call('session.revert', { ...params(t), clientMsgId: newKey(), ...(force ? { force: true } : {}) }),
    undo: (checkpoint) => client.call('session.revert', { sessionId, checkpoint, clientMsgId: newKey() }),
  }
}

const list = <T,>(xs: readonly T[] | null | undefined): readonly T[] => xs ?? []

// The daemon's reasons, in a person's words. Ones this doesn't know are the daemon's own.
export function whyWords(c: Conflict): string {
  if (c.why.includes('changed outside this session')) return 'it was changed after this turn, by you or another program'
  if (c.why.includes("isn't what this session last left")) return 'it was changed since omni last touched it'
  if (c.why.includes('changed while the revert ran')) return 'it changed while omni was putting things back'
  if (c.why.includes('Trash')) return 'it couldn’t be moved to the Trash'
  return sentence(c.why).replace(/\.$/, '')
}

// A section of what a put back does or would do: a heading and its files.
export type Part = { tone: 'ok' | 'quiet' | 'bad'; text: string; paths: { path: string; why?: string }[] }

const files = (n: number) => (n === 1 ? '1 file' : `${n} files`)

// planParts says what a dry run found would happen, before anything is done.
export function planParts(o: Outcome): Part[] {
  const parts: Part[] = []
  const trashed = new Set(list(o.trashed))
  const moves = list(o.moved)
  const movedTo = new Set(moves.map((m) => m.to))
  const movedFrom = new Set(moves.map((m) => m.from))
  const folders = new Set(list(o.folders))
  const restored = list(o.restored).filter((p) => !movedTo.has(p) && !folders.has(p))
  const removed = list(o.removed).filter((p) => !movedFrom.has(p) && !folders.has(p))
  const foldersGone = list(o.removed).filter((p) => folders.has(p))
  const toTrash = removed.filter((p) => trashed.has(p))
  const away = removed.filter((p) => !trashed.has(p))
  if (moves.length) parts.push({ tone: 'ok', text: `Moved back to where ${moves.length === 1 ? 'it was' : 'they were'} before this turn`, paths: moves.map((m) => ({ path: m.to, why: `from ${m.from}` })) })
  if (restored.length) parts.push({ tone: 'ok', text: `Go back to how ${restored.length === 1 ? 'it was' : 'they were'} before this turn`, paths: restored.map((path) => ({ path })) })
  if (toTrash.length) parts.push({ tone: 'ok', text: `Made by this turn, so ${toTrash.length === 1 ? 'it goes' : 'they go'} to the Trash`, paths: toTrash.map((path) => ({ path })) })
  if (away.length) parts.push({ tone: 'ok', text: 'Made by this turn, so taken away', paths: away.map((path) => ({ path })) })
  if (foldersGone.length) parts.push({ tone: 'quiet', text: `${foldersGone.length === 1 ? 'A folder' : 'Folders'} this turn made, taken away once empty`, paths: foldersGone.map((path) => ({ path })) })
  if (list(o.later).length) parts.push({ tone: 'quiet', text: `A later turn changed ${list(o.later).length === 1 ? 'this' : 'these'} too, and that is put back as well`, paths: list(o.later).map((path) => ({ path })) })
  return parts.concat(leftAlone(o))
}

// What isn't put back, and why: the same before and after.
function leftAlone(o: Outcome): Part[] {
  const parts: Part[] = []
  if (list(o.kept).length) parts.push({ tone: 'quiet', text: 'Changed since by you or another program, so left as they are', paths: list(o.kept).map((path) => ({ path })) })
  if (list(o.notKept).length) parts.push({ tone: 'quiet', text: 'Not put back: omni never keeps copies of these (secrets such as .env, ignored files and very large files)', paths: list(o.notKept).map((path) => ({ path })) })
  if (list(o.conflicts).length) parts.push({ tone: 'bad', text: 'Couldn’t be put back', paths: list(o.conflicts).map((c) => ({ path: c.path, why: whyWords(c) })) })
  return parts
}

// What a plan comes to, for its buttons. blocked is a dry run the daemon would refuse:
// forcible says force would get past every reason.
export function planState(o: Outcome): { nothing: boolean; blocked: boolean; forcible: boolean } {
  const conflicts = list(o.conflicts)
  const work = list(o.restored).length + list(o.removed).length
  return { nothing: work === 0 && conflicts.length === 0, blocked: conflicts.length > 0, forcible: conflicts.length > 0 && conflicts.every((c) => !c.fixed) }
}

// resultLine sums up what a put back did, in one sentence. A folder is not a file: one
// made again or taken away is said apart, so the count is the files a person had.
export function resultLine(o: Outcome): string {
  const folders = new Set(list(o.folders))
  const isFile = (p: string) => !folders.has(p)
  const moves = list(o.moved)
  const movedTo = new Set(moves.map((m) => m.to))
  const movedFrom = new Set(moves.map((m) => m.from))
  const trashedAll = new Set(list(o.trashed))
  const moved = moves.length
  const restored = list(o.restored).filter((p) => isFile(p) && !movedTo.has(p)).length
  const trashed = [...trashedAll].filter(isFile).length
  const removed = list(o.removed).filter((p) => isFile(p) && !movedFrom.has(p) && !trashedAll.has(p)).length
  const foldersBack = list(o.restored).filter((p) => folders.has(p)).length
  const foldersGone = list(o.removed).filter((p) => folders.has(p)).length
  if (!o.reverted) return list(o.conflicts).length ? 'Nothing was changed: some files were changed since, and putting them back would lose that.' : 'Nothing was changed.'
  if (o.repeat) return 'That was already put back.'
  const done: string[] = []
  if (moved) done.push(`moved ${files(moved)} back to where ${moved === 1 ? 'it was' : 'they were'}`)
  if (restored) done.push(`put back ${files(restored)}`)
  if (trashed) done.push(`moved ${files(trashed)} this turn made to the Trash`)
  if (removed) done.push(`took away ${files(removed)} this turn made`)
  if (foldersBack) done.push(`made ${folderWords(foldersBack)} again`)
  if (foldersGone) done.push(`took away ${folderWords(foldersGone)} this turn made, once empty`)
  if (done.length === 0) {
    return list(o.conflicts).length ? 'Nothing was put back.' : 'Nothing needed putting back: the files were already as they were before this turn.'
  }
  const s = done.join(', and ')
  // A file the turn moved to the Trash comes back out of it when it is still there as
  // it went; one that isn't came back from omni's copy, and the Trash may hold another.
  const left = list(o.trashLeft).length
  const more = left ? ` ${left === 1 ? '1 file' : `${left} files`} came back from omni's copy, so the Trash may still hold another.` : ''
  return s[0]!.toUpperCase() + s.slice(1) + '.' + more
}

const folderWords = (n: number) => (n === 1 ? '1 folder' : `${n} folders`)

// resultParts is what didn't go back after a put back, and why.
export const resultParts = (o: Outcome): Part[] => leftAlone(o)

// failWords says why a put back couldn't even start.
export function failWords(e: unknown): string {
  if (e instanceof RpcError && e.code === 'session_busy') return 'omni is still working in this session. Stop it, or wait for it to finish, then try again.'
  const msg = e instanceof Error ? e.message : String(e)
  if (msg.includes('changed no files')) return 'This turn didn’t change any files omni keeps copies of, so there’s nothing to put back.'
  if (msg.includes('checkpoints start after')) return 'omni no longer keeps copies from this turn, so it can’t be put back. Copies are kept for 30 days.'
  return sentence(msg)
}
