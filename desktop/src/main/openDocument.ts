import { execFile } from 'node:child_process'
import { lstat, realpath, stat } from 'node:fs/promises'
import { isAbsolute, join, relative, sep } from 'node:path'

// Opening a document a turn changed, in the person's own app for it. The
// renderer shows agent text, so it names a session and a path, never a file to open:
// this side asks the daemon where that session works, and opens only an Office file
// inside it, through the system's own opener.

export type OpenDeps = {
  // The session's working tree: its read-write folder, as the daemon has it.
  workspace(sessionId: string): Promise<string | undefined>
  realpath(path: string): Promise<string>
  isFile(path: string): Promise<boolean>
  // The system's opener. It answers with an error's words, or '' when it opened.
  open(path: string): Promise<string>
  // Asks the person before a macro-enabled file opens. True only when they said to open it.
  confirmMacros(path: string): Promise<boolean>
  // Which file a path is, not following a link at its end: undefined when it isn't a
  // regular file.
  identity(path: string): Promise<string | undefined>
  // Marks a file as come from outside (macOS's quarantine), unless it already is, not
  // following a link at its end. It answers with an error's words, or '' when done.
  quarantine(path: string): Promise<string>
}

const OFFICE = /\.(docx|docm|pptx|pptm|xlsx|xlsm)$/i
const MACRO = /\.(docm|pptm|xlsm)$/i

// What the question before a macro-enabled file says. A file an agent wrote carries no
// download mark, so Office opens it without Protected View: its macros are a click away.
// The name is shown with anything hidden or direction-changing in it spelled out.
export const MACRO_NOTE = {
  message: (name: string) => `Open “${shownName(name)}”? It can hold macros.`,
  detail: 'An agent may have written this file, and Office opens it without Protected View, so its macros could run once enabled. Open it only if you know what it holds.',
  open: 'Open',
  cancel: 'Cancel',
}

const HIDDEN = /[\u0000-\u001f\u007f-\u009f\p{Cf}\p{Default_Ignorable_Code_Point}\u2028\u2029]/gu
export const shownName = (name: string) => name.replace(HIDDEN, (ch) => `[U+${(ch.codePointAt(0) as number).toString(16).toUpperCase().padStart(4, '0')}]`)

// openDocument opens one of a session's Office files. It answers with a sentence to
// show when it didn't, or undefined when it did.
export async function openDocument(deps: OpenDeps, sessionId: unknown, path: unknown): Promise<string | undefined> {
  if (typeof sessionId !== 'string' || !sessionId || typeof path !== 'string' || !path) return 'There’s no file to open.'
  if (!OFFICE.test(path)) return 'Only Word, PowerPoint and Excel files open from here.'
  if (isAbsolute(path) || path.includes('\0') || path.split(/[\\/]/).includes('..')) return 'That file isn’t in the session’s folder.'
  let root: string | undefined
  try {
    root = await deps.workspace(sessionId)
  } catch {
    return 'omni didn’t say where this session works, so nothing was opened.'
  }
  if (!root) return 'This session has no folder of its own to open files from.'
  let file: string
  try {
    root = await deps.realpath(root)
    file = await deps.realpath(join(root, path))
  } catch {
    return 'That file isn’t there any more.'
  }
  // A link inside the folder can point out of it: what opens is where it ends up.
  const inside = relative(root, file)
  if (!inside || inside.startsWith(`..${sep}`) || inside === '..' || isAbsolute(inside) || !OFFICE.test(file)) return 'That file isn’t in the session’s folder.'
  const was = await deps.identity(file)
  if (!was || !(await deps.isFile(file))) return 'That file isn’t there any more.'
  // What opens is where the path ends up, so the question goes by that name.
  if (MACRO.test(file) && !(await deps.confirmMacros(file))) return 'It wasn’t opened.'
  // An agent may have written it, so it opens as a download would: macOS's mark makes
  // Office open it in Protected View, with its own guard on macros. The mark stays,
  // and omni takes a file that carries one as outside content when a session reads it.
  const unmarked = await deps.quarantine(file)
  if (unmarked) return `It wasn’t opened, as omni couldn’t mark it as written by an agent: ${unmarked}`
  // While the question was up, a running session could have put something else in its
  // place: what opens has to be the file that was asked about and marked.
  try {
    if ((await deps.realpath(join(root, path))) !== file || (await deps.identity(file)) !== was) return 'That file changed while it was being opened, so it wasn’t.'
  } catch {
    return 'That file isn’t there any more.'
  }
  const failed = await deps.open(file)
  return failed ? `It couldn’t be opened: ${failed}` : undefined
}

const XATTR = '/usr/bin/xattr'
const QUARANTINE = 'com.apple.quarantine'
const run = (args: string[]) =>
  new Promise<string>((resolve) => execFile(XATTR, args, { timeout: 10_000 }, (error, _out, err) => resolve(error ? String(err || error.message).trim() || 'xattr failed' : '')))

const read = (args: string[]) =>
  new Promise<string | undefined>((resolve) => execFile(XATTR, args, { timeout: 10_000 }, (error, out) => resolve(error ? undefined : String(out).trim())))

// downloaded says a quarantine value's flags carry the download bit (0x1).
export const downloaded = (value: string | undefined): boolean => {
  if (value === undefined) return false
  const flags = Number.parseInt(value.split(';')[0] ?? '', 16)
  return Number.isFinite(flags) && (flags & 1) === 1
}

export const fileDeps = {
  identity: async (p: string) => {
    try {
      const s = await lstat(p, { bigint: true })
      return s.isFile() ? `${s.dev}:${s.ino}` : undefined
    } catch {
      return undefined
    }
  },
  // A browser's mark, with its download bit, is kept as it is. Any other is replaced:
  // the agent could have set one without that bit, which counts as no download.
  quarantine: async (p: string) => {
    if (process.platform !== 'darwin') return ''
    if (downloaded(await read(['-s', '-p', QUARANTINE, p]))) return ''
    return run(['-s', '-w', QUARANTINE, `0083;${Math.floor(Date.now() / 1000).toString(16)};omni;`, p])
  },
  realpath: (p: string) => realpath(p),
  isFile: async (p: string) => {
    try {
      return (await stat(p)).isFile()
    } catch {
      return false
    }
  },
}
