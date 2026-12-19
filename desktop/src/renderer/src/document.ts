import { type DocumentFile, type DocumentFinding, type DocumentMark, type DocumentPagesResult, isKind, type LogState, putBacks } from '@ergonlabs/omni-client'

// The document pane's reach. Pages are drawn by the daemon's sandboxed worker
// from the turn's checkpoints and come back as data, never as a URL. Opening the file
// goes through the main process, which checks it is the session's own.
export type DocumentApi = {
  pages(turn: string, path: string, side: Side, pages?: number[]): Promise<DocumentPagesResult>
  // Opens the file as it is now, in the person's own app for it.
  open(path: string): Promise<void>
  // The documents to show in place of the log's, for the fixtures only.
  shownDocuments?: DocumentChange[]
}

export type Side = 'before' | 'after'

export type Format = 'docx' | 'pptx' | 'xlsx' | 'pdf'

// A document a turn changed: the guard's check of it, and the turn's diff of it.
export type DocumentChange = {
  turn: string
  path: string
  format: Format
  change?: string // created, modified, deleted, as the turn's diff says
  check?: DocumentFile
  patch?: string
  omitted: number
  // putBack says a put back since has taken the file back to before this turn: what
  // the pane shows is how the turn left it, not the file now.
  putBack?: boolean
}

export function formatOf(path: string): Format | undefined {
  const dot = path.lastIndexOf('.')
  if (dot <= path.lastIndexOf('/')) return undefined
  const ext = path.slice(dot + 1).toLowerCase()
  if (ext === 'docx' || ext === 'docm') return 'docx'
  if (ext === 'pptx' || ext === 'pptm') return 'pptx'
  if (ext === 'xlsx' || ext === 'xlsm') return 'xlsx'
  if (ext === 'pdf') return 'pdf'
  return undefined
}

export const baseName = (path: string) => path.slice(path.lastIndexOf('/') + 1)

// The app the file opens in, by its kind. The system picks: it's whatever opens it
// from Finder, which is Word for most people.
export const appName = (format: Format) => (format === 'docx' ? 'Word' : format === 'pptx' ? 'PowerPoint' : format === 'pdf' ? 'your PDF viewer' : 'Excel')

// documentsIn is the Office files the loaded log's turns changed, the latest first. A
// turn's check and its diff are joined by the turn: the check is named for it, and so
// is the turn's own diff.
export function documentsIn(log: LogState): DocumentChange[] {
  const found = new Map<string, DocumentChange>()
  const order: string[] = []
  const at = (turn: string, path: string): DocumentChange | undefined => {
    const format = formatOf(path)
    if (!format) return undefined
    const key = `${turn}\n${path}`
    let d = found.get(key)
    if (!d) {
      d = { turn, path, format, omitted: 0 }
      found.set(key, d)
      order.push(key)
    }
    return d
  }
  const turnAt = new Map<string, number>()
  for (const { item, turn: counted } of log.rows) {
    if (isKind(item, 'diff') && !item.toolCallId && item.id.startsWith('diff:')) {
      const turn = item.id.slice('diff:'.length)
      turnAt.set(turn, counted)
      for (const c of item.changes ?? []) {
        const d = at(turn, c.path)
        if (!d) continue
        d.change = c.change
        d.patch = c.patch ?? undefined
        d.omitted = c.omitted ?? 0
      }
    } else if (isKind(item, 'document_check')) {
      for (const f of item.files ?? []) {
        const d = at(item.turn, f.path)
        if (d) d.check = f
      }
    }
  }
  const back = putBacks(log)
  return order.reverse().map((k) => {
    const d = found.get(k)!
    const was = back.get(d.path)
    const counted = turnAt.get(d.turn)
    return was !== undefined && counted !== undefined && was <= counted ? { ...d, putBack: true } : d
  })
}

// ------------------------------------------------------------------ the diff --

// A place in one side of a change, as the diff names it: a page of the preview, a
// slide, a sheet, or why no page is known.
export type Place = { label: string; pages: number[] }

export type OfficeChange = { kind: string; before?: Place; after?: Place; lines: { op: '-' | '+'; text: string }[] }

export type OfficePatch = { changes: OfficeChange[]; notes: string[] }

const HEAD = /^@@ (.+) @@$/

function place(label: string): Place {
  const slide = /^slide (\d+)$/.exec(label)
  if (slide) return { label, pages: [Number(slide[1])] }
  const page = /^page (\d+) \(preview\)$/.exec(label)
  if (page) return { label: `page ${page[1]}`, pages: [Number(page[1])] }
  const pages = /^pages ([\d,]+) \(preview\)$/.exec(label)
  if (pages) {
    const list = pages[1]!.split(',').map(Number).filter((n) => n > 0)
    return { label: `pages ${list.join(', ')}`, pages: list }
  }
  return { label, pages: [] }
}

// parseOfficePatch reads the daemon's Office diff: a header per change naming its kind
// and where it is on each side, then its lines. The text is the document's, and is only
// ever shown as text.
export function parseOfficePatch(patch: string | undefined): OfficePatch {
  const out: OfficePatch = { changes: [], notes: [] }
  if (!patch) return out
  let cur: OfficeChange | undefined
  for (const line of patch.split('\n')) {
    const head = HEAD.exec(line)
    if (head) {
      const [kind, ...parts] = head[1]!.split('; ')
      cur = { kind: kind ?? '', lines: [] }
      for (const p of parts) {
        if (p.startsWith('before ')) cur.before = place(p.slice('before '.length))
        else if (p.startsWith('after ')) cur.after = place(p.slice('after '.length))
      }
      out.changes.push(cur)
    } else if (cur && (line.startsWith('- ') || line.startsWith('+ '))) {
      cur.lines.push({ op: line[0] as '-' | '+', text: line.slice(2) })
    } else if (line.trim() && !line.startsWith('--- ') && !line.startsWith('+++ ')) {
      cur = undefined
      out.notes.push(line)
    }
  }
  return out
}

// A row of the pane: one page of the document before the turn and after it, by number.
export type PageRow = { page: number; before: boolean; after: boolean }

// changedPages is the pages a turn's changes are on, on each side, joined by number: a
// paragraph on page 2 before and after is one row, a slide only added is after only.
export function changedPages(patch: OfficePatch): PageRow[] {
  const rows = new Map<number, PageRow>()
  const add = (n: number, side: Side) => {
    const r = rows.get(n) ?? { page: n, before: false, after: false }
    r[side] = true
    rows.set(n, r)
  }
  for (const c of patch.changes) {
    for (const n of c.before?.pages ?? []) add(n, 'before')
    for (const n of c.after?.pages ?? []) add(n, 'after')
  }
  return [...rows.values()].sort((a, b) => a.page - b.page)
}

// The words for a change's kind and place, as a reader says them.
export function changeWords(c: OfficeChange): string {
  const where = c.before && c.after && c.before.label !== c.after.label ? `${c.before.label} → ${c.after.label}` : (c.after ?? c.before)?.label
  const kind = c.kind ? c.kind[0]!.toUpperCase() + c.kind.slice(1) : 'Changed'
  return where ? `${kind}, ${where}` : kind
}

// ------------------------------------------------------------------ the check --

// The findings a person reads: everything but a check that couldn't run for a reason
// of the machine's, which is said once, quietly, as "not checked".
export function problems(check: DocumentFile | undefined): DocumentFinding[] {
  return (check?.findings ?? []).filter((f) => f.kind !== 'not_checked')
}

export function notChecked(check: DocumentFile | undefined): DocumentFinding[] {
  return (check?.findings ?? []).filter((f) => f.kind === 'not_checked')
}

// checkWords sums a check up in a line, for the transcript and the pane's head.
export function checkWords(check: DocumentFile | undefined): { text: string; tone: 'ok' | 'bad' | 'quiet' } {
  if (!check) return { text: 'Not checked yet', tone: 'quiet' }
  const n = problems(check).length
  if (!check.opens) return { text: 'Doesn’t open', tone: 'bad' }
  if (n > 0) return { text: n === 1 ? '1 problem' : `${n} problems`, tone: 'bad' }
  if (notChecked(check).length > 0) return { text: 'Opens; some checks couldn’t run', tone: 'quiet' }
  return { text: check.formulas ? `Opens, ${check.formulas} formulas agree` : 'Opens, nothing lost', tone: 'ok' }
}

export const FINDING_TITLES: Record<string, string> = {
  not_opened: 'Doesn’t open',
  dropped: 'Lost',
  lost_parts: 'Parts gone',
  removed_text: 'Text removed',
  added_macros: 'Macros added',
  added_links: 'Outside links added',
  empty_values: 'Empty formula values',
  stale_values: 'Out-of-date values',
  disagreement: 'Engines disagree',
  not_checked: 'Not checked',
}

export const findingTitle = (f: DocumentFinding) => FINDING_TITLES[f.kind] ?? f.kind

// A data URL for a page the daemon drew. The page is PNG bytes in base64, and nothing
// else is put in the URL.
export const pageURL = (png: string | null | undefined) => (png ? `data:image/png;base64,${png}` : undefined)

// ------------------------------------------------------------------ PDFs --

// A PDF is drawn by the daemon's worker a few pages at a time, and the pane
// holds one range of them. Nothing here, or anywhere in the app, reads the PDF.
export const PDF_RANGE = 4

// The range of pages that holds page n, of a file with count pages: ranges begin at 1.
export function rangeOf(n: number, count?: number): { first: number; last: number } {
  const first = Math.max(1, Math.floor((Math.max(1, n) - 1) / PDF_RANGE) * PDF_RANGE + 1)
  return { first, last: count ? Math.min(count, first + PDF_RANGE - 1) : first + PDF_RANGE - 1 }
}

// The kinds of mark the pane knows how to say. A kind it doesn't know is still drawn,
// plainly, with the daemon's label: mismatches are 'mismatch'.
export const MARK_KINDS: Record<string, string> = { hidden: 'Hidden text', mismatch: 'Text and picture disagree' }

export const markKind = (m: DocumentMark) => (m.kind in MARK_KINDS ? m.kind : 'other')
export const markTitle = (m: DocumentMark) => MARK_KINDS[m.kind] ?? 'Marked'

// A box on the page as CSS percentages. The daemon sends fractions of the image from
// its top left, so this only scales them, and keeps them on the page.
export function boxStyle(b: readonly number[]): { left: string; top: string; width: string; height: string } | undefined {
  if (b.length !== 4 || b.some((n) => !Number.isFinite(n))) return undefined
  const [l, t, r, bo] = b.map((n) => Math.min(1, Math.max(0, n))) as [number, number, number, number]
  if (r <= l || bo <= t) return undefined
  const pc = (n: number) => `${Math.round(n * 10000) / 100}%`
  return { left: pc(l), top: pc(t), width: pc(r - l), height: pc(bo - t) }
}

// ------------------------------------------------------------- spotting changes --

// A line of the Office diff is the document's own item: its anchor (p11, s2.sp2,
// Sheet1!4:4), a style or cell in brackets, and its text. Line is that, taken apart,
// so the pane can show the words and keep the anchor quiet.
export type Line = { anchor: string; style?: string; text: string }

const LINE = /^(\S+)(?: \(continued\))?(?: \(([^()\n]{1,80})\))? ?([\s\S]*)$/

// A cell's line, whose anchor is its row and may hold spaces from the sheet's name:
// "Q3 plan!5:5 (C5) C5 =SUM(C1:C4) → 10".
const CELL = /^(.+?) \(([A-Z]{1,3}[0-9]{1,7})\) \2 ([\s\S]*)$/

export function lineParts(raw: string): Line {
  const cell = CELL.exec(raw)
  if (cell) return { anchor: cell[1]!, style: cell[2]!, text: cell[3]! }
  const m = LINE.exec(raw)
  if (!m) return { anchor: '', text: raw }
  const [, anchor, style, text] = m
  // A cell's text starts with its own reference, which the style already is.
  const body = style && text!.startsWith(style + ' ') ? text!.slice(style.length + 1) : text!
  return { anchor: anchor!, style, text: body }
}

// A run of words on one side of a changed line: kept, or only on this side.
export type Word = { text: string; changed: boolean }

const MAX_WORDS = 600

// wordDiff marks the words that differ between the two sides of a change, so a figure
// that changed in a long paragraph stands out. Past MAX_WORDS a side it marks every
// word, which is no worse than the lines alone.
export function wordDiff(before: string, after: string): { before: Word[]; after: Word[] } {
  const a = before.split(/(\s+)/).filter((t) => t !== '')
  const b = after.split(/(\s+)/).filter((t) => t !== '')
  if (a.length > MAX_WORDS || b.length > MAX_WORDS) return { before: [{ text: before, changed: true }], after: [{ text: after, changed: true }] }
  // Longest common subsequence, by table: small enough at these sizes.
  const n = a.length
  const m = b.length
  const t = Array.from({ length: n + 1 }, () => new Uint16Array(m + 1))
  for (let i = n - 1; i >= 0; i--) for (let j = m - 1; j >= 0; j--) t[i]![j] = a[i] === b[j] ? t[i + 1]![j + 1]! + 1 : Math.max(t[i + 1]![j]!, t[i]![j + 1]!)
  const raw = { before: [] as Word[], after: [] as Word[] }
  let i = 0
  let j = 0
  while (i < n || j < m) {
    if (i < n && j < m && a[i] === b[j]) {
      raw.before.push({ text: a[i++]!, changed: false })
      raw.after.push({ text: b[j++]!, changed: false })
    } else if (j < m && (i === n || t[i]![j + 1]! >= t[i + 1]![j]!)) raw.after.push({ text: b[j++]!, changed: true })
    else raw.before.push({ text: a[i++]!, changed: true })
  }
  return { before: runs(raw.before), after: runs(raw.after) }
}

// runs joins words into runs. A space is part of a change only between two changed
// words, so a mark never ends in a space.
function runs(words: Word[]): Word[] {
  const word = (k: number, step: number) => {
    for (let x = k + step; x >= 0 && x < words.length; x += step) if (/\S/.test(words[x]!.text)) return words[x]
    return undefined
  }
  const out: Word[] = []
  words.forEach((w, k) => {
    const changed = /\S/.test(w.text) ? w.changed : !!(word(k, -1)?.changed && word(k, 1)?.changed)
    const last = out[out.length - 1]
    if (last && last.changed === changed) last.text += w.text
    else out.push({ text: w.text, changed })
  })
  return out
}

// The verb of a change's kind: what happened to it.
export type Verb = 'added' | 'removed' | 'changed' | 'moved' | 'renamed' | 'other'

export function verbOf(kind: string): { verb: Verb; noun: string } {
  const [first, ...rest] = kind.split(' ')
  const verbs: Verb[] = ['added', 'removed', 'changed', 'moved', 'renamed']
  if (verbs.includes(first as Verb)) return { verb: first as Verb, noun: rest.join(' ') || 'item' }
  return { verb: 'other', noun: kind || 'change' }
}

const plural = (noun: string, n: number) => (n === 1 ? noun : noun.endsWith('s') ? noun : `${noun}s`)

// changeSummary counts what changed, by kind, in the words a person would use:
// "2 cells changed", "1 paragraph added".
export function changeSummary(patch: OfficePatch): { verb: Verb; text: string }[] {
  const counts = new Map<string, { verb: Verb; noun: string; n: number }>()
  for (const c of patch.changes) {
    const { verb, noun } = verbOf(c.kind)
    const key = `${verb} ${noun}`
    const at = counts.get(key) ?? { verb, noun, n: 0 }
    at.n++
    counts.set(key, at)
  }
  return [...counts.values()].map(({ verb, noun, n }) => ({ verb, text: verb === 'other' ? `${n} ${plural(noun, n)}` : `${n} ${plural(noun, n)} ${verb}` }))
}

// A changed cell, as a row of the pane's table: where it is, and its value on each side.
export type CellRow = { sheet: string; cell: string; before?: string; after?: string; verb: Verb }

const SHEET = /^sheet "?(.*?)"?$/

// cellRows is a workbook's changed cells, from the diff. A change that isn't a cell
// isn't one of them, and is shown as the other changes are.
export function cellRows(patch: OfficePatch): CellRow[] {
  const rows: CellRow[] = []
  for (const c of patch.changes) {
    const { verb, noun } = verbOf(c.kind)
    if (noun !== 'cell') continue
    const minus = c.lines.find((l) => l.op === '-')
    const plus = c.lines.find((l) => l.op === '+')
    const a = minus ? lineParts(minus.text) : undefined
    const b = plus ? lineParts(plus.text) : undefined
    const place = (c.after ?? c.before)?.label ?? ''
    rows.push({ sheet: SHEET.exec(place)?.[1] ?? place, cell: b?.style ?? a?.style ?? '', before: a?.text && cellWords(a.text), after: b?.text && cellWords(b.text), verb })
  }
  return rows
}

// cellWords puts a cell's text as the diff has it into words a person reads: a formula
// that was saved without its value is "not worked out yet", and the change of a cell's
// kind says what it became rather than naming the file's internals.
export function cellWords(text: string): string {
  return text
    .replace(/ \(value type: (\w+)\)$/, (_, kind: string) => ` (as ${kind === 'number' ? 'a number' : kind})`)
    .replace(/→ \(no value saved\)/, '→ not worked out yet')
}

// chartRows is the charts a turn added, removed or changed in a workbook, one plain
// sentence each: the pane can't draw them, so it says what they are.
export function chartRows(patch: OfficePatch): { verb: Verb; text: string }[] {
  const rows: { verb: Verb; text: string }[] = []
  for (const c of patch.changes) {
    const { verb, noun } = verbOf(c.kind)
    if (noun !== 'chart') continue
    const line = c.lines.find((l) => l.op === '+') ?? c.lines[0]
    const text = line ? lineParts(line.text).text : 'a chart'
    const sheet = SHEET.exec((c.after ?? c.before)?.label ?? '')?.[1]
    rows.push({ verb, text: `${verb[0]!.toUpperCase()}${verb.slice(1)} a ${text}${sheet ? `, on ${sheet}` : ''}` })
  }
  return rows
}

// pageCounts is how many changes touch each page or slide, on either side.
export function pageCounts(patch: OfficePatch): Map<number, number> {
  const out = new Map<number, number>()
  for (const c of patch.changes) {
    for (const n of new Set([...(c.before?.pages ?? []), ...(c.after?.pages ?? [])])) out.set(n, (out.get(n) ?? 0) + 1)
  }
  return out
}
