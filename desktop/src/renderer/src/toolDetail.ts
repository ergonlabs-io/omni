// What a tool wrote, as something to read. All of it is untrusted text.
export type ToolDetail = {
  command?: string
  problem?: string // why it failed, as sentences
  text?: string
  note?: string
  facts: string[] // how it ended, in the app's words
  rest?: string // anything this build can't read, as JSON
}

const ANSI = /\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07]*\x07/g
export const stripAnsi = (text: string): string => text.replace(ANSI, '')

export const record = (value: unknown): Record<string, unknown> | undefined =>
  value !== null && typeof value === 'object' && !Array.isArray(value) ? (value as Record<string, unknown>) : undefined

const SHOWN = ['output', 'error', 'exitCode', 'wallMs', 'outputBytes', 'note']

// What omni tells the agent after a person's no (event.RefusedText, event.StoppedText):
// the person gave the no and has no use for reading it back. Only the exact text at the
// end of the result goes; Verbose still has it.
const FOR_AGENT = [
  "A no is about what you were trying to do, not only this step: don't look for another way to do it. " +
    "If the person said what to do instead, do that; if not, stop and tell them plainly what you couldn't do.",
  "The person asked you to stop: don't try anything else, and don't look for another way to do this.",
]
export const withoutAgentAdvice = (text: string): string => {
  for (const said of FOR_AGENT) if (text.endsWith(` ${said}`)) return text.slice(0, -said.length - 1)
  return text
}

// The fields of omni's own tools that this app has read, shown or left out on purpose.
// A field one of them grows later still shows, as JSON, and Verbose has everything.
const KNOWN: Record<string, string[]> = {
  bash: ['signal', 'taskId', 'state', 'outputFile', 'offset', 'nextOffset', 'for_agent'],
  read: ['path', 'content', 'startLine', 'endLine', 'totalLines', 'nextOffset'],
  search: ['matches', 'truncated'],
  edit: ['status', 'message', 'files', 'anchors'],
  todo: ['steps'],
  message: ['id', 'to', 'urgent', 'waiting', 'topic', 'paths', 'dropped', 'expires_at', 'cancelled', 'pending', 'superseded', 'refused', 'channel', 'queued', 'unnamed'],
  spawn: ['session', 'status', 'summary', 'artifacts'],
  trash: ['status', 'message', 'trashed', 'failed'],
}

// stopped ends a sentence the daemon wrote the way an error is written, with no full stop.
export const stopped = (text: string): string => (/[.!?…:]$/.test(text.trimEnd()) ? text.trimEnd() : `${text.trimEnd()}.`)
const capital = (text: string): string => (/^[a-z]+(\s|$)/.test(text) && !text.startsWith('omni') ? text[0]!.toUpperCase() + text.slice(1) : text)

// A refusal with a code, a message and sometimes a hint, as the edit tool writes one.
function refusal(error: Record<string, unknown>, title: string): string | undefined {
  const { message, hint, path, lines } = error
  if (typeof message !== 'string' || !message) return undefined
  const where = typeof path === 'string' && path && !title.includes(path) && !message.includes(path) ? `${path}: ` : ''
  const at = Array.isArray(lines) && lines.length > 0 ? ` (${lines.length === 1 ? 'line' : 'lines'} ${lines.join(', ')})` : ''
  const said = stopped(`${where}${where ? message : capital(message)}${at}`)
  return typeof hint === 'string' && hint ? `${said} ${stopped(capital(hint))}` : said
}

// toolDetail reads the shapes omni's own tools log, and falls back to JSON for the rest,
// so nothing a daemon sends is lost. It returns undefined when there's nothing to open.
export function toolDetail(input: unknown, output: unknown, title: string, tool = ''): ToolDetail | undefined {
  const detail: ToolDetail = { facts: [] }
  const command = record(input)?.command
  if (typeof command === 'string' && command !== title) detail.command = command
  const out = record(output)
  const known = Object.hasOwn(KNOWN, tool) ? KNOWN[tool] : undefined
  if (typeof output === 'string') {
    detail.text = withoutAgentAdvice(stripAnsi(output))
  } else if (out) {
    const error = record(out.error)
    if (error) detail.problem = refusal(error, title)
    const text = [out.output, known && (out.content ?? out.matches ?? out.summary), out.error].find((v) => typeof v === 'string' && v)
    if (typeof text === 'string') detail.text = withoutAgentAdvice(stripAnsi(text).trimEnd())
    if (typeof out.note === 'string') detail.note = out.note
    if (typeof out.exitCode === 'number') detail.facts.push(`Exit ${out.exitCode}`)
    if (typeof out.wallMs === 'number') detail.facts.push(`${(out.wallMs / 1000).toFixed(1)}s`)
    if (tool === 'edit') editFacts(out, detail)
    if (tool === 'trash') trashFacts(out, detail)
    if (tool === 'search' && out.truncated === true) detail.facts.push('Cut short')
    if (tool === 'read' && typeof out.startLine === 'number' && typeof out.endLine === 'number' && out.endLine > 0) {
      detail.facts.push(`Lines ${out.startLine}–${out.endLine}${typeof out.totalLines === 'number' ? ` of ${out.totalLines}` : ''}`)
    }
    if (tool === 'bash' && typeof out.signal === 'string' && out.signal) detail.facts.push(`Signal ${out.signal}`)
    const hidden = new Set([...SHOWN, ...(known ?? [])])
    // An error this build can't read as one stays in the JSON.
    if (error && !detail.problem) hidden.delete('error')
    const rest = Object.fromEntries(Object.entries(out).filter(([k]) => !hidden.has(k)))
    if (Object.keys(rest).length > 0) detail.rest = JSON.stringify(rest, null, 2)
  } else if (output != null) {
    detail.rest = JSON.stringify(output, null, 2)
  }
  if (input != null && !record(input)) detail.rest = JSON.stringify({ input, output }, null, 2)
  // How long it took isn't worth opening a row for, on its own.
  const empty = !detail.command && !detail.problem && !detail.text && !detail.note && detail.rest === undefined && (tool !== 'edit' || detail.facts.length === 0)
  return empty ? undefined : detail
}

// trashFacts says what a step that moves files to the Trash did, from what it reports
// moved and what it reports couldn't go: that a file can be taken back from the Trash
// is said only of a file that is there. Why a file couldn't go is quoted as it came.
function trashFacts(out: Record<string, unknown>, detail: ToolDetail): void {
  const paths = (list: unknown): Record<string, unknown>[] => (Array.isArray(list) ? list.map(record).filter((f): f is Record<string, unknown> => typeof f?.path === 'string') : [])
  const trashed = paths(out.trashed)
  const failed = paths(out.failed)
  if (trashed.length > 0) {
    const them = trashed.length === 1 ? 'it' : 'them'
    detail.note = `Moved ${trashed.length === 1 ? `“${trashed[0]!.path as string}”` : `${trashed.length} files`} to the Trash. You can take ${them} back from the Trash, or by putting this turn back.`
  }
  if (failed.length > 0) {
    const lines = failed.map((f) => `“${f.path as string}”${typeof f.why === 'string' && f.why ? `: ${f.why}` : ''}`)
    detail.problem = `${failed.length === 1 ? 'This file' : 'These files'} couldn’t be moved to the Trash, and ${failed.length === 1 ? 'is' : 'are'} still where ${failed.length === 1 ? 'it was' : 'they were'}: ${lines.join('; ')}`
  } else if (trashed.length === 0 && typeof out.message === 'string' && out.message) {
    // Refused before anything moved, such as a path it may not touch.
    detail.problem = out.message
  }
}

function editFacts(out: Record<string, unknown>, detail: ToolDetail): void {
  const files = Array.isArray(out.files) ? out.files.map(record) : []
  // A file an edit deleted went to the Trash, as one the trash step moves: said from
  // the files the edit reports are there, not from its message.
  const trashed = files.filter((f) => typeof f?.path === 'string' && typeof f?.trash === 'string' && f.trash)
  if (trashed.length > 0) {
    const them = trashed.length === 1 ? 'it' : 'them'
    detail.note = `Moved ${trashed.length === 1 ? `“${trashed[0]!.path as string}”` : `${trashed.length} files`} to the Trash. You can take ${them} back from the Trash, or by putting this turn back.`
  }
  if (typeof out.message === 'string' && out.message) detail.note ??= out.message
  if (out.status === 'rejected' && !detail.problem && !detail.text) detail.problem = 'The edit was rejected, and nothing was changed.'
  // One file is named in the title and counted on the row. More are listed here.
  if (files.length < 2) return
  for (const f of files) {
    if (typeof f?.path === 'string') detail.facts.push(`${typeof f.change === 'string' ? `${f.change} ` : ''}${f.path}`)
  }
}
