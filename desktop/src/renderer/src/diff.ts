// A unified patch as rows to draw. It's agent-written, so it's only ever split into
// lines here: nothing in it is interpreted beyond the hunk counts.
export type DiffLine = { kind: 'context' | 'add' | 'del' | 'hunk' | 'note'; text: string; old?: number; new?: number }

export type SideRow = { hunk?: string; left?: DiffLine; right?: DiffLine }

const HUNK = /^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@/

export function parsePatch(patch: string): DiffLine[] {
  const lines: DiffLine[] = []
  let old = 0
  let next = 0
  let oldLeft = 0 // the counts say where a hunk stops, so a removed "--- x" is still a line
  let newLeft = 0
  for (const line of patch.split('\n')) {
    const hunk = oldLeft <= 0 && newLeft <= 0 ? HUNK.exec(line) : null
    if (hunk) {
      old = Number(hunk[1])
      next = Number(hunk[3])
      oldLeft = hunk[2] === undefined ? 1 : Number(hunk[2])
      newLeft = hunk[4] === undefined ? 1 : Number(hunk[4])
      lines.push({ kind: 'hunk', text: line })
    } else if (line.startsWith('\\')) {
      if (lines.length > 0) lines.push({ kind: 'note', text: line.slice(2) })
    } else if (oldLeft > 0 && line.startsWith('-')) {
      lines.push({ kind: 'del', text: line.slice(1), old: old++ })
      oldLeft--
    } else if (newLeft > 0 && line.startsWith('+')) {
      lines.push({ kind: 'add', text: line.slice(1), new: next++ })
      newLeft--
    } else if (oldLeft > 0 && newLeft > 0) {
      lines.push({ kind: 'context', text: line.slice(1), old: old++, new: next++ })
      oldLeft--
      newLeft--
    }
    // Anything else is a header, or the end of the text.
  }
  return lines
}

// sideBySide lines up each run of removals with the additions that follow it.
export function sideBySide(lines: DiffLine[]): SideRow[] {
  const rows: SideRow[] = []
  let dels: DiffLine[] = []
  let adds: DiffLine[] = []
  const flush = () => {
    for (let i = 0; i < Math.max(dels.length, adds.length); i++) rows.push({ left: dels[i], right: adds[i] })
    dels = []
    adds = []
  }
  for (const line of lines) {
    if (line.kind === 'del') dels.push(line)
    else if (line.kind === 'add') adds.push(line)
    else {
      flush()
      if (line.kind === 'hunk') rows.push({ hunk: line.text })
      else if (line.kind === 'note') rows.push({ left: line })
      else rows.push({ left: line, right: line })
    }
  }
  flush()
  return rows
}

// visible is the slice of rows to draw, with a screen's worth either side.
export function visible(total: number, rowHeight: number, scrollTop: number, height: number): [number, number] {
  const over = Math.ceil(height / rowHeight)
  const first = Math.max(0, Math.floor(scrollTop / rowHeight) - over)
  return [first, Math.min(total, Math.ceil((scrollTop + height) / rowHeight) + over)]
}

// Wrapping. A wrapped row is as tall as its longest half, in whole lines, so both sides
// of a side-by-side row stay level and a line number always sits beside its first line.
const TAB_STOP = 4

// columns is how wide a line is once its tabs open to the next stop.
export function columns(text: string): number {
  let n = 0
  for (const ch of text) n += ch === '\t' ? TAB_STOP - (n % TAB_STOP) : 1
  return n
}

// wrappedLines is how many lines of `cols` columns a text takes. An empty line is one.
export const wrappedLines = (text: string, cols: number): number => Math.max(1, Math.ceil(columns(text) / Math.max(1, cols)))

// offsets is where each row starts, with the total height last, so any row's place is a
// lookup and the sheet's height is one number.
export function offsets(heights: number[]): number[] {
  const out = new Array<number>(heights.length + 1)
  out[0] = 0
  for (let i = 0; i < heights.length; i++) out[i + 1] = (out[i] as number) + (heights[i] as number)
  return out
}

// visibleAt is visible() for rows of different heights: the slice to draw, with a
// screen's worth either side. `at` is offsets().
export function visibleAt(at: number[], scrollTop: number, height: number): [number, number] {
  const total = at.length - 1
  // The last row that starts at or before y.
  const rowAt = (y: number) => {
    let lo = 0
    let hi = total
    while (lo < hi) {
      const mid = (lo + hi + 1) >> 1
      if ((at[mid] as number) <= y) lo = mid
      else hi = mid - 1
    }
    return lo
  }
  const first = rowAt(Math.max(0, scrollTop - height))
  const last = Math.min(total, rowAt(scrollTop + 2 * height) + 1)
  return [first, last]
}
