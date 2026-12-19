import { useEffect, useMemo, useRef, useState } from 'react'
import { type DocumentMark, type DocumentPage, RpcError } from '@ergonlabs/omni-client'
import { Grip } from './BrowserPane'
import {
  appName,
  baseName,
  boxStyle,
  cellRows,
  chartRows,
  changedPages,
  changeSummary,
  changeWords,
  checkWords,
  type DocumentApi,
  type DocumentChange,
  findingTitle,
  lineParts,
  markKind,
  markTitle,
  notChecked,
  type OfficeChange,
  type OfficePatch,
  pageCounts,
  type PageRow,
  pageURL,
  parseOfficePatch,
  PDF_RANGE,
  problems,
  rangeOf,
  type Side,
  verbOf,
  wordDiff,
} from './document'
import { Icon, Spinner } from './Icon'
import { Menu, type MenuEntry } from './Menu'
import { sentence } from './sentence'

// What the pane says about its pages before the daemon has said it. The daemon's own
// sentence replaces it with the first pages that come back.
export const APPROXIMATE =
  "This preview may differ a little from how Word or PowerPoint draws it, and it leaves out watermarks. Open the file to see it exactly."

// MAX_ROWS is how many changed pages the pane draws: one call a side.
const MAX_ROWS = 8

type Props = {
  api?: DocumentApi
  documents: DocumentChange[] // the latest first
  target?: { turn: string; path: string }
  onTarget: (t: { turn: string; path: string }) => void
  offline?: boolean
  over?: boolean
  width: number
  onWidth: (w: number) => void
  onClose: () => void
  // Pages already drawn, for the gallery's fixtures only.
  shown?: Partial<Record<Side, Drawn>>
  // The same for a PDF: the range of pages it is on, and which side.
  shownPdf?: { side: Side; first: number; drawn: Drawn }
}

// What a side's call gave: its pages by number, or the daemon's no.
export type Drawn = { pages: Map<number, DocumentPage>; absent?: boolean; approximate?: string; error?: string; loading?: boolean; count?: number }

const said = (e: unknown) => sentence(e instanceof RpcError || e instanceof Error ? e.message : String(e))

// DocumentPane shows the Office file a turn changed: the pages it changed as they
// were and as it left them, the guard's findings, and the turn's diff. The daemon's
// worker draws the pages from the turn's checkpoints; this only shows them.
export function DocumentPane({ api, documents, target, onTarget, offline, over, width, onWidth, onClose, shown, shownPdf }: Props) {
  const doc = (target && documents.find((d) => d.turn === target.turn && d.path === target.path)) ?? documents[0]
  const patch = useMemo(() => parseOfficePatch(doc?.patch), [doc?.patch])
  const rows = useMemo(() => (doc ? pageRows(doc, patch) : []), [doc, patch])
  const drawn = useSides(api, doc, rows, offline, shown)
  const pdf = doc?.format === 'pdf'
  const [opening, setOpening] = useState(false)
  const [note, setNote] = useState<string>()
  const [zoom, setZoom] = useState<{ page: number; side: Side }>()
  useEffect(() => {
    setNote(undefined)
    setZoom(undefined)
  }, [doc?.turn, doc?.path])

  const open = async () => {
    if (!api || !doc) return
    setNote(undefined)
    setOpening(true)
    try {
      await api.open(doc.path)
    } catch (e) {
      setNote(said(e))
    } finally {
      setOpening(false)
    }
  }

  const approximate = drawn.after?.approximate ?? drawn.before?.approximate ?? APPROXIMATE
  const menu: MenuEntry[] = documents.map((d, i) => ({
    type: 'item',
    label: `${d.path}${documents.findIndex((x) => x.path === d.path) !== i ? ' (an earlier turn)' : ''}`,
    checked: d === doc,
    onSelect: () => onTarget({ turn: d.turn, path: d.path }),
  }))

  return (
    <aside className={over ? 'browser document over' : 'browser document'} style={{ width }} aria-label="Document">
      <Grip width={width} onWidth={onWidth} label="Resize the document pane" />
      <div className="browser-head">
        <div className="document-title">
          {doc && documents.length > 1 ? (
            <Menu
              label="Documents this session changed"
              title={doc.path}
              trigger={
                <>
                  <Icon name="file" size={14} />
                  <span className="document-name">{baseName(doc.path)}</span>
                  <Icon name="chevronDown" size={12} />
                </>
              }
              entries={menu}
            />
          ) : (
            <span className="document-one" title={doc?.path}>
              <Icon name="file" size={14} />
              <span className="document-name">{doc ? baseName(doc.path) : 'Document'}</span>
            </span>
          )}
        </div>
        <div className="browser-head-acts">
          {doc && doc.change !== 'deleted' && !pdf && (
            <button className="btn small" disabled={!api || opening} title={`Open the file as it is now, in your own app for ${doc.format === 'docx' ? 'Word documents' : doc.format === 'pptx' ? 'decks' : 'workbooks'}`} onClick={() => void open()}>
              {opening ? <Spinner size={12} /> : <Icon name="popOut" size={13} />}
              Open in {appName(doc.format)}
            </button>
          )}
          <button className="icon-btn" aria-label="Close the document pane" title="Close  ⌘⇧E" onClick={onClose}>
            <Icon name="x" size={14} />
          </button>
        </div>
      </div>

      {!doc ? (
        <div className="browser-body">
          <div className="browser-empty">
            <div className="browser-empty-icon">
              <Icon name="file" size={18} />
            </div>
            <h2>No documents yet</h2>
            <p>When the agent changes a Word document or a deck, it shows here: the pages it changed, before and after, what omni’s check found, and the diff.</p>
          </div>
        </div>
      ) : (
        <div className="document-scroll">
          {note && (
            <div className="browser-note" role="status">
              <Icon name="info" size={14} />
              <span>{note}</span>
              <button className="icon-btn small" aria-label="Dismiss" onClick={() => setNote(undefined)}>
                <Icon name="x" size={12} />
              </button>
            </div>
          )}
          <p className="document-path" title={doc.path}>
            {doc.path}
            <span className="document-change"> · {doc.change === 'created' || doc.check?.new ? 'made this turn' : doc.change === 'deleted' ? 'deleted this turn' : 'changed this turn'}{doc.putBack ? ', then put back' : ''}</span>
          </p>
          {doc.putBack && (
            <p className="document-quiet" role="note">
              You put this back since, so it’s as it was before this turn. What’s shown here is how this turn left it.
            </p>
          )}

          {pdf ? <PdfNote /> : <Findings doc={doc} />}

          {pdf && <PdfPages key={`${doc.turn}\n${doc.path}`} api={api} doc={doc} offline={offline} shown={shownPdf} />}

          {doc.format !== 'xlsx' && !pdf && (
            <section className="document-section" aria-label="Pages">
              <h3>{doc.format === 'pptx' ? 'Slides' : 'Pages'} it changed</h3>
              <p className="document-approx" role="note">
                <Icon name="info" size={13} />
                <span>{approximate}</span>
              </p>
              {offline && <p className="document-quiet">Reconnecting, so no pages are drawn.</p>}
              <Pages doc={doc} rows={rows} drawn={drawn} counts={pageCounts(patch)} onZoom={(page, side) => setZoom({ page, side })} />
            </section>
          )}

          {!pdf && <Changes patch={patch} doc={doc} />}
        </div>
      )}
      {doc && zoom && <Zoom unit={doc.format === 'pptx' ? 'Slide' : 'Page'} at={zoom} drawn={drawn} onSide={(side) => setZoom({ ...zoom, side })} onClose={() => setZoom(undefined)} />}
    </aside>
  )
}

// pageRows is what the pane draws: the pages the diff names, or the first page when the
// diff names none, as for a file the turn made.
export function pageRows(doc: DocumentChange, patch: OfficePatch): PageRow[] {
  if (doc.format === 'xlsx' || doc.format === 'pdf') return []
  const rows = changedPages(patch)
  if (rows.length > 0) return rows.slice(0, MAX_ROWS)
  return [{ page: 1, before: doc.change !== 'created' && !doc.check?.new, after: doc.change !== 'deleted' }]
}

// useSides asks for each side's pages once per document, and keeps them while it's shown.
function useSides(api: DocumentApi | undefined, doc: DocumentChange | undefined, rows: PageRow[], offline: boolean | undefined, shown?: Partial<Record<Side, Drawn>>) {
  const [drawn, setDrawn] = useState<Partial<Record<Side, Drawn>>>(shown ?? {})
  const key = doc ? `${doc.turn}\n${doc.path}\n${rows.map((r) => `${r.page}${r.before ? 'b' : ''}${r.after ? 'a' : ''}`).join(',')}` : ''
  useEffect(() => {
    if (shown || !api || !doc || offline || rows.length === 0) return
    let gone = false
    setDrawn({})
    for (const side of ['before', 'after'] as Side[]) {
      const want = rows.filter((r) => r[side]).map((r) => r.page)
      if (want.length === 0) continue
      setDrawn((d) => ({ ...d, [side]: { pages: new Map(), loading: true } }))
      void (async () => {
        const pages = new Map<number, DocumentPage>()
        let ask = want
        try {
          // A reply carries what fits; the rest is asked for again.
          for (let tries = 0; ask.length > 0 && tries < MAX_ROWS; tries++) {
            const r = await api.pages(doc.turn, doc.path, side, ask)
            if (gone) return
            if (r.absent) {
              setDrawn((d) => ({ ...d, [side]: { pages, absent: true, approximate: r.approximate } }))
              return
            }
            for (const p of r.pages ?? []) pages.set(p.page, p)
            ask = ask.filter((n) => !pages.has(n) && (r.pageCount ?? 0) >= n)
            setDrawn((d) => ({ ...d, [side]: { pages: new Map(pages), approximate: r.approximate, count: r.pageCount ?? undefined, loading: ask.length > 0 } }))
            if (!r.left) break
          }
        } catch (e) {
          if (!gone) setDrawn((d) => ({ ...d, [side]: { pages, error: said(e) } }))
        }
      })()
    }
    return () => {
      gone = true
    }
    // key stands for doc and rows.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [api, key, offline, shown])
  return drawn
}

function Findings({ doc }: { doc: DocumentChange }) {
  // What the check found was about how the turn left the file, which is gone.
  if (doc.putBack) {
    return (
      <section className="document-section" aria-label="What omni’s check found">
        <h3>
          omni’s check
          <span className="document-verdict quiet">Put back</span>
        </h3>
        <p className="document-quiet">What the check found was about this turn’s version, which you put back.</p>
      </section>
    )
  }
  const found = problems(doc.check)
  const skipped = notChecked(doc.check)
  const words = checkWords(doc.check)
  return (
    <section className="document-section" aria-label="What omni’s check found">
      <h3>
        omni’s check
        <span className={`document-verdict ${words.tone}`}>{words.text}</span>
      </h3>
      {!doc.check && <p className="document-quiet">omni checks every Office file a turn changes, after the turn. It only reports: it changes nothing.</p>}
      {found.length > 0 && (
        <ul className="document-findings">
          {found.map((f, i) => (
            <li key={`${f.kind}:${f.feature ?? ''}:${i}`}>
              <span className="document-finding-mark" aria-hidden>
                <Icon name="alert" size={13} />
              </span>
              <div>
                <strong>
                  {findingTitle(f)}
                  {f.feature ? `: ${f.feature}` : ''}
                </strong>
                {/* omni's sentence; the document's own words in it are quoted and cut by the daemon. */}
                <p>{f.text}</p>
                {f.recalculate && <p className="document-quiet">Recalculating the workbook puts it right. The agent was told how.</p>}
              </div>
            </li>
          ))}
        </ul>
      )}
      {skipped.map((f, i) => (
        <p key={i} className="document-quiet">
          Not checked: {f.text}
        </p>
      ))}
    </section>
  )
}

function Pages({ doc, rows, drawn, counts, onZoom }: { doc: DocumentChange; rows: PageRow[]; drawn: Partial<Record<Side, Drawn>>; counts?: Map<number, number>; onZoom: (page: number, side: Side) => void }) {
  const unit = doc.format === 'pptx' ? 'Slide' : 'Page'
  // The worker's no is the same for both sides: said once, in place of the pages.
  const refused = drawn.after?.error ?? drawn.before?.error
  if (refused && (drawn.after?.error || !rows.some((r) => r.after)) && (drawn.before?.error || !rows.some((r) => r.before))) {
    return (
      <p className="document-refused" role="status">
        <Icon name="alert" size={13} />
        <span>{refused}</span>
      </p>
    )
  }
  return (
    <div className="document-pages">
      <div className="document-sides" aria-hidden>
        <span>Before</span>
        <span>After</span>
      </div>
      {rows.map((r) => (
        <div key={r.page} className="document-row" role="group" aria-label={`${unit} ${r.page}, before and after`}>
          <div className="document-row-label">
            {unit} {r.page}
            {!!counts?.get(r.page) && (
              <button className="document-row-count" title="Show what changed here" onClick={() => document.getElementById(`change-page-${r.page}`)?.scrollIntoView({ block: 'nearest', behavior: 'smooth' })}>
                {counts.get(r.page) === 1 ? '1 change' : `${counts.get(r.page)} changes`}
              </button>
            )}
          </div>
          <div className="document-pair">
            <PageView side="before" row={r} drawn={drawn.before} unit={unit} onZoom={() => onZoom(r.page, 'before')} />
            <PageView side="after" row={r} drawn={drawn.after} unit={unit} onZoom={() => onZoom(r.page, 'after')} />
          </div>
        </div>
      ))}
    </div>
  )
}

function PageView({ side, row, drawn, unit, onZoom }: { side: Side; row: PageRow; drawn?: Drawn; unit: string; onZoom: () => void }) {
  const page = drawn?.pages.get(row.page)
  const label = `${unit} ${row.page}, ${side === 'before' ? 'before the turn' : 'after the turn'}`
  if (page) {
    return (
      <figure className="document-page">
        <button className="document-page-btn" title={`${label}. Click to enlarge.`} onClick={onZoom}>
          <PageImage page={page} alt={label} />
        </button>
      </figure>
    )
  }
  let text = ''
  if (drawn?.absent) text = side === 'before' ? 'Not there before this turn' : 'Gone after this turn'
  else if (drawn?.error) text = drawn.error
  else if (!row[side]) text = side === 'before' ? `Not on this ${unit.toLowerCase()} before` : `Not on this ${unit.toLowerCase()} after`
  else if (drawn && !drawn.loading && drawn.count !== undefined && row.page > drawn.count) text = `The file has ${drawn.count} ${unit.toLowerCase()}s`
  return (
    <figure className={text ? 'document-page none' : 'document-page waiting'} aria-label={label}>
      {text ? <span>{text}</span> : drawn?.loading || !drawn ? <Spinner size={16} /> : <span>No page</span>}
    </figure>
  )
}

// Zoom is one page at the pane's full width, flipping between before and after in place,
// which is how a change is easiest to see.
function Zoom({ unit, at, drawn, onSide, onClose }: { unit: string; at: { page: number; side: Side }; drawn: Partial<Record<Side, Drawn>>; onSide: (s: Side) => void; onClose: () => void }) {
  const close = useRef<HTMLButtonElement>(null)
  useEffect(() => close.current?.focus(), [])
  const page = drawn[at.side]?.pages.get(at.page)
  const other: Side = at.side === 'before' ? 'after' : 'before'
  return (
    <div
      className="document-zoom"
      role="dialog"
      aria-label={`${unit} ${at.page}`}
      onKeyDown={(e) => {
        if (e.key === 'Escape') {
          e.stopPropagation()
          onClose()
        } else if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') onSide(other)
      }}
    >
      <div className="document-zoom-head">
        <span className="document-zoom-title">
          {unit} {at.page}
        </span>
        <div className="seg" role="radiogroup" aria-label="Which side">
          {(['before', 'after'] as Side[]).map((s) => (
            <button key={s} role="radio" aria-checked={at.side === s} className={at.side === s ? 'seg-btn on' : 'seg-btn'} disabled={!drawn[s]?.pages.get(at.page)} onClick={() => onSide(s)}>
              {s === 'before' ? 'Before' : 'After'}
            </button>
          ))}
        </div>
        <button ref={close} className="icon-btn" aria-label="Back to all pages" title="Back  Esc" onClick={onClose}>
          <Icon name="x" size={14} />
        </button>
      </div>
      <div className="document-zoom-body">
        {page ? (
          <>
            <figure className="document-page">
              <PageImage page={page} alt={`${unit} ${at.page}, ${at.side === 'before' ? 'before the turn' : 'after the turn'}`} />
            </figure>
            <MarkList marks={page.marks ?? []} />
          </>
        ) : (
          <p className="document-quiet">Not drawn.</p>
        )}
      </div>
    </div>
  )
}

function Changes({ patch, doc }: { patch: OfficePatch; doc: DocumentChange }) {
  const summary = changeSummary(patch)
  const cells = doc.format === 'xlsx' ? cellRows(patch) : []
  const charts = doc.format === 'xlsx' ? chartRows(patch) : []
  const others = doc.format === 'xlsx' ? patch.changes.filter((c) => !['cell', 'chart'].includes(verbOf(c.kind).noun)) : patch.changes
  const firstOn = new Set<number>()
  return (
    <section className="document-section" aria-label="What changed">
      <h3>What changed</h3>
      {summary.length > 0 && (
        <ul className="document-summary" aria-label="Changes in brief">
          {summary.map((s) => (
            <li key={s.text} className={`document-verb ${s.verb}`}>
              {s.text}
            </li>
          ))}
        </ul>
      )}
      {doc.format === 'xlsx' && <p className="document-quiet">omni doesn’t draw a workbook’s pages, so the cells that changed are here.</p>}
      {patch.changes.length === 0 && patch.notes.length === 0 && <p className="document-quiet">{doc.patch === undefined ? 'The turn’s diff isn’t loaded.' : 'Nothing in its text changed.'}</p>}
      {charts.length > 0 && (
        <ul className="document-summary" aria-label="Charts">
          {charts.map((c) => (
            <li key={c.text} className={`document-verb ${c.verb}`}>
              {c.text}
            </li>
          ))}
        </ul>
      )}
      {cells.length > 0 && <CellTable rows={cells} />}
      {others.map((c, i) => {
        // The first change on a page is where that page's count in the pages above leads.
        const page = (c.after ?? c.before)?.pages[0]
        const id = page !== undefined && !firstOn.has(page) ? `change-page-${page}` : undefined
        if (page !== undefined) firstOn.add(page)
        return <ChangeBlock key={i} change={c} id={id} />
      })}
      {patch.notes.map((n, i) => (
        <p key={i} className="document-quiet">
          {n}
        </p>
      ))}
      {doc.omitted > 0 && patch.notes.length === 0 && <p className="document-quiet">{doc.omitted} more changes aren’t shown.</p>}
    </section>
  )
}

// ChangeBlock is one change: what kind and where, then its text on each side, with
// the words that differ marked when it is one line changed for another.
function ChangeBlock({ change: c, id }: { change: OfficeChange; id?: string }) {
  const { verb } = verbOf(c.kind)
  const minus = c.lines.filter((l) => l.op === '-')
  const plus = c.lines.filter((l) => l.op === '+')
  const paired = minus.length === 1 && plus.length === 1
  const words = paired ? wordDiff(lineParts(minus[0]!.text).text, lineParts(plus[0]!.text).text) : undefined
  return (
    <div id={id} className={`document-change-block ${verb}`}>
      <div className="dl hunk">
        <span className={`document-verb ${verb}`}>{changeWords(c)}</span>
      </div>
      {c.lines.map((l, j) => {
        const parts = lineParts(l.text)
        const side = l.op === '-' ? words?.before : words?.after
        return (
          <div key={j} className={l.op === '-' ? 'dl del' : 'dl add'}>
            <span className="ln" aria-label={l.op === '-' ? 'removed' : 'added'}>
              {l.op}
            </span>
            <code>
              {parts.anchor && (
                <span className="document-anchor" title="Where it is in the file">
                  {parts.style ? `${parts.anchor} ${parts.style}` : parts.anchor}{' '}
                </span>
              )}
              {side
                ? side.map((w, k) =>
                    w.changed ? (
                      <mark key={k} className={l.op === '-' ? 'word-del' : 'word-add'}>
                        {w.text}
                      </mark>
                    ) : (
                      <span key={k}>{w.text}</span>
                    ),
                  )
                : parts.text}
            </code>
          </div>
        )
      })}
    </div>
  )
}

// CellTable is a workbook's changed cells, a row each: before and after side by side,
// with what differs marked.
function CellTable({ rows }: { rows: ReturnType<typeof cellRows> }) {
  return (
    <table className="document-cells" aria-label="Cells that changed">
      <thead>
        <tr>
          <th scope="col">Sheet</th>
          <th scope="col">Cell</th>
          <th scope="col">Before</th>
          <th scope="col">After</th>
        </tr>
      </thead>
      <tbody>
        {rows.map((r, i) => {
          const words = r.before !== undefined && r.after !== undefined ? wordDiff(r.before, r.after) : undefined
          const cell = (side: 'before' | 'after') => {
            const text = r[side]
            if (text === undefined) return <span className="document-quiet">{side === 'before' ? 'empty' : 'gone'}</span>
            const ws = words?.[side]
            if (!ws) return <mark className={side === 'before' ? 'word-del' : 'word-add'}>{text}</mark>
            return ws.map((w, k) => (w.changed ? <mark key={k} className={side === 'before' ? 'word-del' : 'word-add'}>{w.text}</mark> : <span key={k}>{w.text}</span>))
          }
          return (
            <tr key={i} className={`document-verb-row ${r.verb}`}>
              <td>{r.sheet}</td>
              <td className="mono">{r.cell}</td>
              <td className="mono">{cell('before')}</td>
              <td className="mono">{cell('after')}</td>
            </tr>
          )
        })}
      </tbody>
    </table>
  )
}

// ------------------------------------------------------------------ PDFs --

// PageImage is a page the daemon drew, and over it the places the model was told about
// where they sit. The marks are the daemon's: fractions of the image, so
// nothing here reads the PDF. A mark's kind picks its colour; one this app doesn't
// know is drawn plainly, and the label still says what it is.
function PageImage({ page, alt }: { page: DocumentPage; alt: string }) {
  const marks = page.marks ?? []
  return (
    <span className="document-img">
      <img src={pageURL(page.png)} width={page.width} height={page.height} alt={alt} draggable={false} />
      {marks.map((m, i) =>
        (m.boxes ?? []).map((b, j) => {
          const style = boxStyle(b)
          return style ? (
            <span key={`${i}:${j}`} className={`document-mark ${markKind(m)}`} style={style} data-mark={i + 1} title={`${markTitle(m)}: ${m.label}`} aria-hidden />
          ) : null
        }),
      )}
    </span>
  )
}

// MarkList says each mark in words: what the model was told about, why a person
// wouldn't see it, and the text itself, as text. The numbers match the boxes.
function MarkList({ marks }: { marks: DocumentMark[] }) {
  if (marks.length === 0) return null
  return (
    <ol className="document-marklist" aria-label="Marked on this page">
      {marks.map((m, i) => (
        <li key={i} className={`document-marked ${markKind(m)}`}>
          <span className="document-mark-n" aria-hidden>
            {i + 1}
          </span>
          <div>
            <strong>{markTitle(m)}</strong>
            <span className="document-mark-label"> · {m.label}</span>
            {m.offPage && <span className="document-mark-label"> · not on the drawn page</span>}
            {m.text && (
              <p>
                <q>{m.text}</q>
              </p>
            )}
          </div>
        </li>
      ))}
    </ol>
  )
}

function PdfNote() {
  return (
    <section className="document-section" aria-label="About these pages">
      <h3>PDF</h3>
      <p className="document-quiet">omni doesn’t compare a PDF between turns, so the pages are shown as the turn left them. It never opens a PDF in the app or in a browser: its worker draws these pages.</p>
    </section>
  )
}

// usePdfRange asks for one range of a PDF's pages on one side, and holds them while
// they are shown. A reply carries what fits, so the rest is asked for again.
function usePdfRange(api: DocumentApi | undefined, doc: DocumentChange, side: Side, first: number, offline: boolean | undefined, shown?: { side: Side; first: number; drawn: Drawn }) {
  const [drawn, setDrawn] = useState<Drawn | undefined>(shown?.drawn)
  useEffect(() => {
    if (shown || !api || offline) return
    let gone = false
    setDrawn({ pages: new Map(), loading: true })
    void (async () => {
      const pages = new Map<number, DocumentPage>()
      let ask = Array.from({ length: PDF_RANGE }, (_, i) => first + i)
      let count: number | undefined
      try {
        for (let tries = 0; ask.length > 0 && tries < PDF_RANGE; tries++) {
          const r = await api.pages(doc.turn, doc.path, side, ask)
          if (gone) return
          if (r.absent) {
            setDrawn({ pages, absent: true, approximate: r.approximate })
            return
          }
          for (const p of r.pages ?? []) pages.set(p.page, p)
          count = r.pageCount ?? count
          ask = ask.filter((n) => !pages.has(n) && (count === undefined || n <= count))
          setDrawn({ pages: new Map(pages), approximate: r.approximate, count, loading: ask.length > 0 && !!r.left })
          if (!r.left) break
        }
      } catch (e) {
        if (!gone) setDrawn({ pages, error: said(e), count })
      }
    })()
    return () => {
      gone = true
    }
    // The turn, file, side and range stand for what is asked.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [api, doc.turn, doc.path, side, first, offline, shown])
  return drawn
}

// PdfPages shows a PDF a range of pages at a time, one side at a time, with the
// places the model was told about marked on them.
function PdfPages({ api, doc, offline, shown }: { api?: DocumentApi; doc: DocumentChange; offline?: boolean; shown?: { side: Side; first: number; drawn: Drawn } }) {
  const had = { before: doc.change !== 'created' && !doc.check?.new, after: doc.change !== 'deleted' }
  const [side, setSide] = useState<Side>(shown?.side ?? (had.after ? 'after' : 'before'))
  const [first, setFirst] = useState(shown?.first ?? 1)
  const [zoom, setZoom] = useState<number>()
  const drawn = usePdfRange(api, doc, side, first, offline, shown)
  const count = drawn?.count
  const { last } = rangeOf(first, count)
  const approximate = drawn?.approximate
  const pages = Array.from({ length: last - first + 1 }, (_, i) => first + i)
  const marked = pages.reduce((n, p) => n + (drawn?.pages.get(p)?.marks?.length ?? 0), 0)
  const go = (f: number) => {
    setFirst(f)
    setZoom(undefined)
  }
  const refused = drawn?.error && drawn.pages.size === 0
  return (
    <section className="document-section" aria-label="Pages">
      <h3>Pages</h3>
      {approximate && (
        <p className="document-approx" role="note">
          <Icon name="info" size={13} />
          <span>{approximate}</span>
        </p>
      )}
      {offline && <p className="document-quiet">Reconnecting, so no pages are drawn.</p>}
      <div className="document-pdfbar">
        {had.before && had.after && (
          <div className="seg" role="radiogroup" aria-label="Which side">
            {(['before', 'after'] as Side[]).map((s) => (
              <button key={s} role="radio" aria-checked={side === s} className={side === s ? 'seg-btn on' : 'seg-btn'} onClick={() => setSide(s)}>
                {s === 'before' ? 'Before the turn' : 'After the turn'}
              </button>
            ))}
          </div>
        )}
        <span className="document-range" aria-live="polite">
          {count ? `Pages ${first}–${last} of ${count}` : `From page ${first}`}
          {marked > 0 && <span className="document-range-marks"> · {marked === 1 ? '1 place marked' : `${marked} places marked`}</span>}
        </span>
        <div className="document-pager">
          <button className="icon-btn" aria-label="Earlier pages" title="Earlier pages" disabled={first <= 1} onClick={() => go(Math.max(1, first - PDF_RANGE))}>
            <Icon name="arrowLeft" size={14} />
          </button>
          <button className="icon-btn" aria-label="Later pages" title="Later pages" disabled={!count || last >= count} onClick={() => go(first + PDF_RANGE)}>
            <Icon name="arrowRight" size={14} />
          </button>
        </div>
      </div>
      {refused ? (
        <p className="document-refused" role="status">
          <Icon name="alert" size={13} />
          <span>{drawn.error}</span>
        </p>
      ) : drawn?.absent ? (
        <p className="document-quiet">{side === 'before' ? 'The file wasn’t there before this turn.' : 'The file is gone after this turn.'}</p>
      ) : (
        <div className="document-pdf">
          {pages.map((n) => {
            const page = drawn?.pages.get(n)
            const label = `Page ${n}, ${side === 'before' ? 'before the turn' : 'after the turn'}`
            return (
              <div key={n} className="document-pdfpage" role="group" aria-label={label}>
                <div className="document-row-label">Page {n}</div>
                {page ? (
                  <>
                    <figure className="document-page">
                      <button className="document-page-btn" title={`${label}. Click to enlarge.`} onClick={() => setZoom(n)}>
                        <PageImage page={page} alt={label} />
                      </button>
                    </figure>
                    {(page.warnings ?? []).map((w, i) => (
                      <p key={i} className="document-quiet">
                        {w}
                      </p>
                    ))}
                    <MarkList marks={page.marks ?? []} />
                  </>
                ) : count !== undefined && n > count ? null : (
                  <figure className="document-page waiting" aria-label={label}>
                    {drawn?.loading || !drawn ? <Spinner size={16} /> : <span>No page</span>}
                  </figure>
                )}
              </div>
            )
          })}
        </div>
      )}
      {zoom !== undefined && drawn?.pages.get(zoom) && (
        <Zoom unit="Page" at={{ page: zoom, side }} drawn={{ [side]: drawn }} onSide={() => {}} onClose={() => setZoom(undefined)} />
      )}
    </section>
  )
}
