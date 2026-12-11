// Prepares a command for an approval card, so that what a person reads is what
// runs. The text comes from the agent, and a tainted agent may be hostile.

export type CommandLine = { type: 'line'; parts: CommandPart[] } | { type: 'blank'; count: number }
export type CommandPart = { text: string; hidden: boolean }

const MAX_BLANK_RUN = 2

// Controls (but not newline), format characters, and everything Unicode marks as
// default-ignorable, which is what renders as nothing: tag characters, variation
// selectors, joiners, fillers, the Mongolian vowel separator and so on. The Hangul
// fillers are listed too, as some fonts draw them. U+2028 and U+2029 are line
// breaks to a reader. U+2800, the braille blank, draws as a space that trim() keeps.
// Every space but the plain one is marked too (no-break, ideographic, en, em, thin and
// the rest), as each passes for an ordinary space or for the end of a line, and so are
// U+FFFC, the object replacement, and U+1D159, a null notehead, which draw as nothing
// in many fonts.
// The u flag matters: without it an astral character is two surrogates no range names.
const INVISIBLE =
  /[\u0000-\u0009\u000b-\u001f\u007f-\u009f\p{Cf}\p{Default_Ignorable_Code_Point}\u2028\u2029\u2800\u115f\u1160\u3164\uffa0\u00a0\u1680\u2000-\u200a\u202f\u205f\u3000\ufffc\u{1d159}]/u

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
