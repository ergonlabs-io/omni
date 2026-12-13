import { realpath, stat } from 'node:fs/promises'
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
  if (!(await deps.isFile(file))) return 'That file isn’t there any more.'
  // What opens is where the path ends up, so the question goes by that name.
  if (MACRO.test(file) && !(await deps.confirmMacros(file))) return 'It wasn’t opened.'
  const failed = await deps.open(file)
  return failed ? `It couldn’t be opened: ${failed}` : undefined
}

export const fileDeps = {
  realpath: (p: string) => realpath(p),
  isFile: async (p: string) => {
    try {
      return (await stat(p)).isFile()
    } catch {
      return false
    }
  },
}
