import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { ChangedFile } from '@ergonlabs/omni-client'
import { offsets, parsePatch, sideBySide, visible, visibleAt, wrappedLines, type DiffLine, type SideRow } from './diff'
import { languageOf } from './tokenize'
import { useSpans } from './highlight'
import { Tokens } from './Tokens'
import { useStored } from './useView'
import { Icon } from './Icon'
import { Menu } from './Menu'
import { Stat } from './Rows'
import { formatOf } from './document'

const ROW = 22 // pixels. Rows are one height, which is what lets a huge file scroll
const COLLAPSED_OVER = 5000 // changed lines
const NARROW = '(max-width: 899px)'

const LABELS: Record<string, string> = { add: 'Added', delete: 'Deleted', move: 'Moved', copy: 'Copied', binary: 'Binary' }

type Props = {
  files: ChangedFile[]
  path: string
  onPath: (path: string) => void
  onClose: () => void
  active?: boolean
  // Opens an Office file in the document view, where its pages and cells are drawn.
  // Absent when there is no document view, or no turn that changed this file.
  onOpenDocument?: (path: string) => void
}

// DiffView opens over the transcript (§4.8 of docs/design.md). We only have what the
// daemon logged, so there's no expanding context.
export function DiffView({ files, path, onPath, onClose, active = true, onOpenDocument }: Props) {
  const narrow = useNarrow()
  const [unified, setUnified] = useState(false)
  // Remembered for this person, on this machine, like the other things they arrange.
  const [wrap, setWrap] = useStored('omni.diffWrap', false)
  const at = Math.max(0, files.findIndex((f) => f.path === path))
  const file = files[at]

  // You asked for this, so the keys should reach it rather than the composer.
  useEffect(() => {
    if (active) (document.activeElement as HTMLElement | null)?.blur()
  }, [active])

  useEffect(() => {
    if (!active) return
    const onKey = (e: KeyboardEvent) => {
      if (e.metaKey || e.ctrlKey || e.altKey || isTyping(e.target) || document.querySelector('[aria-modal]')) return
      if (e.key === 'Escape') onClose()
      if (e.key === 'w') setWrap(!wrap)
      const step = e.key === 'j' ? 1 : e.key === 'k' ? -1 : 0
      const next = files[at + step]
      if (step && next) onPath(next.path)
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [active, at, files, onClose, onPath, wrap, setWrap])

  if (!file) return null
  const showUnified = unified || narrow

  return (
    <section className="diff" aria-label="Changes">
      <header className="diff-head">
        <span className="diff-nav">
          <button className="icon-btn" disabled={at === 0} aria-label="Previous file" title="Previous file  K" onClick={() => onPath((files[at - 1] as ChangedFile).path)}>
            <Icon name="chevronUp" size={14} />
          </button>
          <button className="icon-btn" disabled={at === files.length - 1} aria-label="Next file" title="Next file  J" onClick={() => onPath((files[at + 1] as ChangedFile).path)}>
            <Icon name="chevronDown" size={14} />
          </button>
        </span>
        <Menu
          label="Changed files"
          title={file.path}
          trigger={
            <>
              <span className="mono diff-path">{file.path}</span>
              <Icon name="chevronDown" size={12} />
            </>
          }
          entries={files.map((f) => ({ type: 'item', label: f.path, checked: f.path === file.path, onSelect: () => onPath(f.path) }))}
        />
        {LABELS[file.change] && <span className="tag">{LABELS[file.change]}</span>}
        <Stat added={file.added} removed={file.removed} />
        <span className="diff-count">
          {at + 1} of {files.length}
        </span>
        {!narrow && (
          <span className="segments" role="group" aria-label="Diff layout">
            <button className={showUnified ? '' : 'on'} aria-pressed={!showUnified} onClick={() => setUnified(false)}>
              Split
            </button>
            <button className={showUnified ? 'on' : ''} aria-pressed={showUnified} onClick={() => setUnified(true)}>
              Unified
            </button>
          </span>
        )}
        <button className={wrap ? 'btn small on' : 'btn small'} aria-pressed={wrap} title="Wrap long lines  W" onClick={() => setWrap(!wrap)}>
          Wrap
        </button>
        <button className="icon-btn" onClick={onClose} aria-label="Close changes" title="Close  Esc">
          <Icon name="x" size={14} />
        </button>
      </header>
      <FileBody key={file.path} file={file} unified={showUnified} wrap={wrap} onOpenDocument={onOpenDocument} />
    </section>
  )
}

export function FileBody({ file, unified, wrap, onOpenDocument }: { file: ChangedFile; unified: boolean; wrap: boolean; onOpenDocument?: (path: string) => void }) {
  const [opened, setOpened] = useState(false)
  const lines = useMemo(() => parsePatch(file.patch ?? ''), [file.patch])
  const big = file.added + file.removed > COLLAPSED_OVER
  // Colour comes from a worker, and arrives when it's ready. Until then, and if it never
  // does, the lines are plain.
  const language = languageOf(file.path)
  const texts = useMemo(() => lines.map((l) => (l.kind === 'hunk' || l.kind === 'note' ? null : l.text)), [lines])
  const found = useSpans(big && !opened ? undefined : language, texts)
  const marks = useMemo(() => {
    const m = new Map<DiffLine, number[]>()
    if (found) lines.forEach((l, i) => found[i] && m.set(l, found[i]))
    return m
  }, [lines, found])

  if (file.change === 'move' && file.from) {
    return (
      <p className="diff-note">
        Moved from <span className="mono">{file.from}</span>. The file itself is the same.
      </p>
    )
  }
  if (file.change === 'copy' && file.from) {
    return (
      <p className="diff-note">
        Copied from <span className="mono">{file.from}</span>, which is still there. The copy is the same.
      </p>
    )
  }
  // An Office file's change is drawn in the document view, not as lines.
  if (lines.length === 0 && formatOf(file.path) && onOpenDocument) {
    return (
      <div className="diff-note">
        <p>{file.change === 'delete' ? 'This document was deleted.' : 'This document’s pages and cells are drawn in the document view.'}</p>
        <button className="btn" onClick={() => onOpenDocument(file.path)}>
          Open in the document view
        </button>
      </div>
    )
  }
  if (file.change === 'binary' || (file.binary && lines.length === 0)) {
    const what = file.change === 'add' ? 'Added. ' : file.change === 'delete' ? 'Deleted. ' : ''
    return <p className="diff-note">{what}It isn’t text, so there’s nothing to show line by line.</p>
  }
  if (lines.length === 0) {
    return (
      <p className="diff-note">
        No patch was recorded for this file. {file.added} added, {file.removed} removed.
      </p>
    )
  }
  if (big && !opened) {
    return (
      <div className="diff-note">
        <p>
          This file changed {file.added + file.removed} lines, so it opens collapsed.
        </p>
        <button className="btn" onClick={() => setOpened(true)}>
          Show it anyway
        </button>
      </div>
    )
  }
  return unified ? <Unified lines={lines} marks={marks} wrap={wrap} /> : <Split lines={lines} marks={marks} wrap={wrap} />
}

// Unwrapped, rows are one height, so a long line can't wrap. The body scrolls sideways
// instead, as wide as the longest line, because a change you can't reach is worse than a
// scrollbar. Wrapped, a row is as tall as its longest half and nothing scrolls sideways.
const TAB = 4
const WIDEST = 1000 // characters, so one minified line can't make a scrollbar useless
const widest = (lines: DiffLine[]): number =>
  Math.min(WIDEST, lines.reduce((most, l) => Math.max(most, l.text.length + (l.text.split('\t').length - 1) * (TAB - 1)), 0))

// What a wrapped row spends on everything but its text, in pixels: a number column and
// its gap (46 + 8), and the padding after the text. The wrapped styles use the same.
const GUTTER = 54
const AFTER = 8

type Marks = Map<DiffLine, number[]>

function Unified({ lines, marks, wrap }: { lines: DiffLine[]; marks: Marks; wrap: boolean }) {
  return (
    <Rows
      total={lines.length}
      width={`calc(${widest(lines)}ch + 116px)`}
      wrap={wrap ? { room: (w) => w - 2 * GUTTER - AFTER, lines: (i, cols) => wrappedLines((lines[i] as DiffLine).text, cols) } : undefined}
      row={(i) => {
        const line = lines[i] as DiffLine
        return (
          <div className={`dl ${line.kind}`}>
            <span className="ln">{line.old ?? ''}</span>
            <span className="ln">{line.new ?? ''}</span>
            <code>
              <Tokens text={line.text} spans={marks.get(line)} />
            </code>
          </div>
        )
      }}
    />
  )
}

function Split({ lines, marks, wrap }: { lines: DiffLine[]; marks: Marks; wrap: boolean }) {
  const rows = useMemo(() => sideBySide(lines), [lines])
  return (
    <Rows
      total={rows.length}
      width={`calc(2 * (${widest(lines)}ch + 72px))`}
      wrap={
        wrap
          ? {
              room: (w) => Math.floor(w / 2) - GUTTER - AFTER,
              // Both halves stand level: the row is as tall as the taller one.
              lines: (i, cols) => {
                const row = rows[i] as SideRow
                if (row.hunk !== undefined) return 1
                return Math.max(row.left ? wrappedLines(row.left.text, cols) : 1, row.right ? wrappedLines(row.right.text, cols) : 1)
              },
            }
          : undefined
      }
      row={(i) => {
        const row = rows[i] as SideRow
        if (row.hunk !== undefined) {
          return (
            <div className="dl hunk">
              <code>{row.hunk}</code>
            </div>
          )
        }
        return (
          <div className="dl-split">
            <Half line={row.left} number={row.left?.old} marks={marks} />
            <Half line={row.right} number={row.right?.new} marks={marks} />
          </div>
        )
      }}
    />
  )
}

// A context line is on both sides, at a different number on each.
function Half({ line, number, marks }: { line: DiffLine | undefined; number: number | undefined; marks: Marks }) {
  if (!line) return <div className="dl blank" />
  return (
    <div className={`dl ${line.kind}`} title={line.text}>
      <span className="ln">{number ?? ''}</span>
      <code>
        <Tokens text={line.text} spans={marks.get(line)} />
      </code>
    </div>
  )
}

type Wrap = { room: (width: number) => number; lines: (row: number, cols: number) => number }

// Rows draws only what's on screen.
function Rows({ total, row, width, wrap }: { total: number; row: (i: number) => React.ReactNode; width: string; wrap?: Wrap }) {
  const box = useRef<HTMLDivElement>(null)
  const probe = useRef<HTMLSpanElement>(null)
  const [view, setView] = useState({ top: 0, height: 600, width: 0, ch: 7.2 })

  useLayoutEffect(() => {
    const el = box.current
    if (!el) return
    const measure = () => setView((v) => ({ top: el.scrollTop, height: el.clientHeight, width: el.clientWidth, ch: (probe.current?.getBoundingClientRect().width ?? 0) / 100 || v.ch }))
    measure()
    const observer = new ResizeObserver(measure)
    observer.observe(el)
    // The width of a character is only known once the font is.
    void document.fonts?.ready.then(measure)
    return () => observer.disconnect()
  }, [])

  // One less column than fits, so a line that only just fits never gets less room than it
  // needs. A row a little too tall is better than a clipped one.
  const cols = wrap ? Math.max(1, Math.floor(wrap.room(view.width) / view.ch) - 1) : 0
  const at = useMemo(() => {
    if (!wrap) return undefined
    return offsets(Array.from({ length: total }, (_, i) => ROW * wrap.lines(i, cols)))
    // wrap is new each render, but what it measures changes only with these.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [!!wrap, total, cols])

  const [first, last] = at ? visibleAt(at, view.top, view.height) : visible(total, ROW, view.top, view.height)
  const place = (i: number) => (at ? (at[i] as number) : i * ROW)
  return (
    <div
      ref={box}
      className={wrap ? 'diff-body wrapped' : 'diff-body'}
      onScroll={(e) => setView((v) => ({ ...v, top: e.currentTarget.scrollTop, height: e.currentTarget.clientHeight }))}
    >
      <div className="diff-sheet" style={{ height: place(total), position: 'relative', minWidth: wrap ? undefined : width }}>
        <span ref={probe} className="diff-probe" aria-hidden>
          {'0'.repeat(100)}
        </span>
        <div style={{ position: 'absolute', top: place(first), left: 0, right: 0 }}>
          {Array.from({ length: last - first }, (_, i) => (
            <div key={first + i} className="dr" style={at ? { height: place(first + i + 1) - place(first + i) } : undefined}>
              {row(first + i)}
            </div>
          ))}
        </div>
      </div>
    </div>
  )
}

function useNarrow(): boolean {
  const [narrow, setNarrow] = useState(() => window.matchMedia(NARROW).matches)
  useEffect(() => {
    const query = window.matchMedia(NARROW)
    const onChange = () => setNarrow(query.matches)
    query.addEventListener('change', onChange)
    return () => query.removeEventListener('change', onChange)
  }, [])
  return narrow
}

export function isTyping(target: EventTarget | null): boolean {
  const el = target as HTMLElement | null
  return !!el && (el.tagName === 'TEXTAREA' || el.tagName === 'INPUT' || el.tagName === 'SELECT' || el.isContentEditable)
}
