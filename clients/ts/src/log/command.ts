// Prepares a command for an approval card, so that what a person reads is what
// runs. The text comes from the agent, and a tainted agent may be hostile.

export type CommandLine = { type: 'line'; parts: CommandPart[] } | { type: 'blank'; count: number }
export type CommandPart = { text: string; hidden: boolean }

const MAX_BLANK_RUN = 2

// Bidi controls, zero-width characters, and every C0/C1 control but newline.
const INVISIBLE = new RegExp(
  '[\\u0000-\\u0009\\u000b-\\u001f\\u007f-\\u009f\\u00ad\\u200b-\\u200f\\u2028-\\u202e\\u2060-\\u206f\\ufeff]',
)

function name(ch: string): string {
  if (ch === '\t') return '⇥'
  if (ch === '\r') return '␍'
  return `U+${(ch.codePointAt(0) as number).toString(16).toUpperCase().padStart(4, '0')}`
}

function parts(line: string): CommandPart[] {
  const out: CommandPart[] = []
  let text = ''
  for (const ch of line) {
    if (INVISIBLE.test(ch)) {
      if (text) out.push({ text, hidden: false })
      text = ''
      out.push({ text: name(ch), hidden: true })
    } else {
      text += ch
    }
  }
  if (text) out.push({ text, hidden: false })
  return out
}

// formatCommand keeps every visible line. A run of blank lines is shortened to a
// marker saying how many, so a payload can't sit out of sight below them.
export function formatCommand(command: string): { lines: CommandLine[]; lineCount: number } {
  const raw = command.split('\n')
  const lines: CommandLine[] = []
  let blanks = 0
  const flush = () => {
    if (blanks > MAX_BLANK_RUN) lines.push({ type: 'blank', count: blanks })
    else for (let i = 0; i < blanks; i++) lines.push({ type: 'line', parts: [] })
    blanks = 0
  }
  for (const line of raw) {
    if (line.trim() === '' && !INVISIBLE.test(line.replace(/[ \t]/g, ''))) {
      blanks++
    } else {
      flush()
      lines.push({ type: 'line', parts: parts(line) })
    }
  }
  flush()
  return { lines, lineCount: raw.length }
}
