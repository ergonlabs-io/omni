// What a set of changed files comes to, in a person's words: moved files are moves, a
// deleted file is deleted, and a count never says "changed" of what was only moved.

// putBack says a put back since has taken the file back to before its turn.
export type Changed = { path: string; change: string; from?: string | null; putBack?: boolean }

const noun = (n: number) => (n === 1 ? '1 file' : `${n} files`)

// changeSummary is one sentence: "Moved 14 files, changed 3 and deleted 1." A file put
// back since is counted as put back, not as what the turn did to it.
export function changeSummary(files: readonly Changed[]): string {
  const count = (...kinds: string[]) => files.filter((f) => !f.putBack && kinds.includes(f.change)).length
  const parts: [string, number][] = [
    ['moved', count('move')],
    ['changed', count('modify', 'binary')],
    ['made', count('add')],
    ['copied', count('copy')],
    ['deleted', count('delete')],
    ['put back', files.filter((f) => f.putBack).length],
  ]
  const some = parts.filter(([, n]) => n > 0)
  if (some.length === 0) return 'Nothing changed'
  const text = some.map(([verb, n], i) => (i === 0 ? `${verb} ${noun(n)}` : `${verb} ${n}`))
  const sentence = text.length === 1 ? text[0]! : `${text.slice(0, -1).join(', ')} and ${text[text.length - 1]}`
  return sentence[0]!.toUpperCase() + sentence.slice(1)
}

const dirOf = (p: string) => (p.includes('/') ? p.slice(0, p.lastIndexOf('/')) : '')

// A run of files moved to one folder.
export type MoveGroup = { to: string; files: (Changed & { from: string })[] }

// moveGroups gathers moved files by the folder they went to, in the order they first appear.
export function moveGroups(files: readonly Changed[]): MoveGroup[] {
  const groups = new Map<string, MoveGroup>()
  for (const f of files) {
    if (f.change !== 'move' || !f.from) continue
    const to = dirOf(f.path)
    const g = groups.get(to) ?? { to, files: [] }
    g.files.push({ ...f, from: f.from })
    groups.set(to, g)
  }
  return [...groups.values()]
}

// moveLine is "Moved 14 files to Photos".
export const moveLine = (g: MoveGroup) => `Moved ${noun(g.files.length)} to ${g.to === '' ? 'the top folder' : g.to}`
