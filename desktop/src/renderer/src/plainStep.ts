// A command step as a plain line, for the row's title. The command itself stays one
// press away under Details, quoted as it ran. A command this doesn't know keeps its
// own title, so nothing is guessed.

const leadingCd = /^\s*cd\s+(?:'[^']*'|"[^"]*"|\S+)\s*&&\s*/

// words splits a command line into its arguments, keeping a quoted one whole.
function words(line: string): string[] {
  return [...line.matchAll(/'([^']*)'|"([^"]*)"|(\S+)/g)].map((m) => m[1] ?? m[2] ?? m[3] ?? '')
}

const base = (path: string) => path.split('/').filter(Boolean).pop() ?? path

const DOC_VERBS: Record<string, string> = { edit: 'Editing', read: 'Reading', show: 'Reading', view: 'Reading', check: 'Checking' }

const SIMPLE: Record<string, string> = {
  mv: 'Moving files',
  cp: 'Copying files',
  mkdir: 'Making a folder',
  ls: 'Looking through a folder',
  find: 'Looking for files',
  cat: 'Reading a file',
  head: 'Reading a file',
  tail: 'Reading a file',
  grep: 'Searching files',
  rg: 'Searching files',
  exiftool: 'Reading a photo’s details',
  mdls: 'Reading a file’s details',
}

// plainStep is the line for a command, or undefined when it isn't one this knows.
export function plainStep(command: string): string | undefined {
  const line = command.replace(leadingCd, '').trim()
  if (!line || /[|;&<>$`(]/.test(line)) return undefined // more than one thing is going on
  const [first, second, third, ...rest] = words(line)
  if (!first) return undefined
  if (/(^|\/)omni$/.test(first) && second === 'doc') {
    const verb = third ? DOC_VERBS[third] : undefined
    const file = rest.find((a) => !a.startsWith('-'))
    if (verb && file) return `${verb} ${base(file)}`
    return verb ? `${verb} a document` : 'Working on a document'
  }
  return SIMPLE[base(first)]
}
