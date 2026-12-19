import { describe, expect, it } from 'vitest'
import { initial, replay } from '@ergonlabs/omni-client'
import { scenarios } from '../../fixtures'
import { BOOK, bookPatch, chartBookPatch, DECK, deckPatch, DOC_TURN, PLAN, planPatch } from '../../fixtures/document'
import { boxStyle, cellRows, chartRows, changedPages, changeSummary, changeWords, checkWords, documentsIn, formatOf, lineParts, pageCounts, parseOfficePatch, rangeOf, wordDiff } from './document'
import { pageRows } from './DocumentPane'

const fixture = (id: string) => scenarios.find((s) => s.id === id)!

describe('documentsIn', () => {
  it('joins a turn’s check and its diff by the turn, Office files only', () => {
    const s = fixture('document')
    const docs = documentsIn(replay(initial(s.session, 0), s.entries))
    expect(docs.map((d) => [d.turn, d.path, d.format, d.change])).toEqual([
      [DOC_TURN, DECK, 'pptx', 'modified'],
      [DOC_TURN, PLAN, 'docx', 'modified'],
    ])
    expect(docs[1]?.check?.findings?.map((f) => f.kind)).toEqual(['dropped', 'lost_parts', 'removed_text'])
    expect(docs[1]?.patch).toBe(planPatch)
  })

  it('marks a document put back since', () => {
    const s = fixture('document')
    const last = s.entries[s.entries.length - 1]!
    const back = { ...last, seq: last.seq + 1, item: { id: 'n-back', kind: 'notice', level: 'info', code: 'checkpoint_reverted', text: 'You put back 1 file', putBack: { turn: DOC_TURN, paths: [PLAN] } } } as typeof last
    const docs = documentsIn(replay(initial(s.session, 0), [...s.entries, back]))
    expect(docs.map((d) => [d.path, !!d.putBack])).toEqual([
      [DECK, false],
      [PLAN, true],
    ])
  })

  it('finds none in a session that changed no Office file', () => {
    const s = fixture('everyday')
    expect(documentsIn(replay(initial(s.session, 0), s.entries))).toEqual([])
  })

  it('knows the formats by extension, macro-enabled ones too', () => {
    expect([formatOf('a.DOCX'), formatOf('b.pptm'), formatOf('c.xlsx'), formatOf('d.txt'), formatOf('docx')]).toEqual(['docx', 'pptx', 'xlsx', undefined, undefined])
  })
})

describe('a PDF', () => {
  it('is a document by its extension, whatever the case', () => {
    expect([formatOf('docs/a.pdf'), formatOf('B.PDF')]).toEqual(['pdf', 'pdf'])
  })

  it('is drawn a range of pages at a time, from the first', () => {
    expect([rangeOf(1), rangeOf(4), rangeOf(5, 37), rangeOf(37, 37), rangeOf(2, 3)]).toEqual([
      { first: 1, last: 4 },
      { first: 1, last: 4 },
      { first: 5, last: 8 },
      { first: 37, last: 37 },
      { first: 1, last: 3 },
    ])
  })

  it('puts a mark where the daemon says, kept on the page', () => {
    expect(boxStyle([0.25, 0.5, 0.75, 0.625])).toEqual({ left: '25%', top: '50%', width: '50%', height: '12.5%' })
    expect(boxStyle([-1, 0.9, 2, 3])).toEqual({ left: '0%', top: '90%', width: '100%', height: '10%' })
    // A box with no size, or that isn't four numbers, is not drawn.
    expect(boxStyle([0.5, 0.5, 0.5, 0.6])).toBeUndefined()
    expect(boxStyle([0.1, 0.2, 0.3])).toBeUndefined()
    expect(boxStyle([0.1, Number.NaN, 0.3, 0.4])).toBeUndefined()
  })
})

describe('the Office diff', () => {
  it('reads the pages each change is on, before and after', () => {
    const p = parseOfficePatch(planPatch)
    expect(p.changes.map((c) => [c.kind, c.before?.pages, c.after?.pages])).toEqual([
      ['changed paragraph', [2], [2]],
      ['added paragraph', undefined, [2]],
      ['removed comment', [2], undefined],
    ])
    expect(p.changes[0]?.lines).toEqual([
      { op: '-', text: 'p11 The pilot costs $40,000 over two quarters.' },
      { op: '+', text: 'p11 The pilot costs $52,000 over three quarters, approved on 4 November.' },
    ])
    expect(changedPages(p)).toEqual([{ page: 2, before: true, after: true }])
    expect(changeWords(p.changes[0]!)).toBe('Changed paragraph, page 2')
  })

  it('reads slides, several pages, sheets and notes', () => {
    expect(changedPages(parseOfficePatch(deckPatch))).toEqual([{ page: 2, before: true, after: true }])
    const several = parseOfficePatch('@@ changed table; before pages 3,4 (preview); after page 5 (preview) @@\n- a\n+ b\n3 changes omitted (9 total).\n')
    expect(changedPages(several)).toEqual([
      { page: 3, before: true, after: false },
      { page: 4, before: true, after: false },
      { page: 5, before: false, after: true },
    ])
    expect(changeWords(several.changes[0]!)).toBe('Changed table, pages 3, 4 → page 5')
    expect(several.notes).toEqual(['3 changes omitted (9 total).'])
    const book = parseOfficePatch(bookPatch)
    expect(changedPages(book)).toEqual([])
    expect(book.changes[0]?.after?.label).toBe('sheet "Sheet1"')
  })

  it('takes no page from a place with none, and nothing from text that only looks like a header', () => {
    const p = parseOfficePatch('@@ added paragraph; after page unavailable (unrendered, ambiguous, or no layout) @@\n+ @@ changed paragraph; after page 9 (preview) @@\n')
    expect(p.changes).toHaveLength(1)
    expect(changedPages(p)).toEqual([])
  })
})

describe('what the pane draws', () => {
  it('draws the first page of a file the turn made, after only', () => {
    const doc = { turn: 't', path: 'a.docx', format: 'docx' as const, change: 'created', omitted: 0 }
    expect(pageRows(doc, parseOfficePatch(''))).toEqual([{ page: 1, before: false, after: true }])
  })

  it('draws no pages of a workbook', () => {
    expect(pageRows({ turn: 't', path: BOOK, format: 'xlsx', omitted: 0 }, parseOfficePatch(bookPatch))).toEqual([])
  })

  it('sums a check up', () => {
    expect(checkWords(undefined).tone).toBe('quiet')
    expect(checkWords({ path: 'a', opens: true }).text).toBe('Opens, nothing lost')
    expect(checkWords({ path: 'a', opens: false, findings: [{ kind: 'not_opened', text: 'x' }] })).toEqual({ text: 'Doesn’t open', tone: 'bad' })
    expect(checkWords({ path: 'a', opens: true, findings: [{ kind: 'not_checked', text: 'no engine' }] }).tone).toBe('quiet')
  })
})

describe('spotting what changed', () => {
  it('takes a diff line apart into its place and its words', () => {
    expect(lineParts('p11 The pilot costs $40,000.')).toEqual({ anchor: 'p11', style: undefined, text: 'The pilot costs $40,000.' })
    expect(lineParts('s2.sp2 (Title 1) Budget: $40,000')).toEqual({ anchor: 's2.sp2', style: 'Title 1', text: 'Budget: $40,000' })
    expect(lineParts('Sheet1!1:1 (B1) B1 40000')).toEqual({ anchor: 'Sheet1!1:1', style: 'B1', text: '40000' })
    expect(lineParts('p4 (continued) more words').text).toBe('more words')
  })

  it('marks only the words that differ, and no space at a mark’s edge', () => {
    const d = wordDiff('costs $40,000 over two quarters', 'costs $52,000 over three quarters')
    expect(d.before).toEqual([
      { text: 'costs ', changed: false },
      { text: '$40,000', changed: true },
      { text: ' over ', changed: false },
      { text: 'two', changed: true },
      { text: ' quarters', changed: false },
    ])
    expect(d.after.filter((w) => w.changed).map((w) => w.text)).toEqual(['$52,000', 'three'])
    // Two changed words side by side are one mark.
    expect(wordDiff('a b c', 'a x y c').after).toEqual([
      { text: 'a ', changed: false },
      { text: 'x y', changed: true },
      { text: ' c', changed: false },
    ])
    expect(wordDiff('same', 'same').after).toEqual([{ text: 'same', changed: false }])
  })

  it('gives up marking words past a size, and marks the whole line', () => {
    const long = Array.from({ length: 700 }, (_, i) => `w${i}`).join(' ')
    expect(wordDiff(long, long + ' x').after).toEqual([{ text: long + ' x', changed: true }])
  })

  it('counts changes by kind, and by page', () => {
    const p = parseOfficePatch(planPatch)
    expect(changeSummary(p)).toEqual([
      { verb: 'changed', text: '1 paragraph changed' },
      { verb: 'added', text: '1 paragraph added' },
      { verb: 'removed', text: '1 comment removed' },
    ])
    expect(pageCounts(p)).toEqual(new Map([[2, 3]]))
    expect(changeSummary(parseOfficePatch('@@ changed cell; before sheet "S"; after sheet "S" @@\n- S!1:1 (A1) A1 1\n+ S!1:1 (A1) A1 2\n@@ changed cell; before sheet "S"; after sheet "S" @@\n- S!2:2 (A2) A2 1\n+ S!2:2 (A2) A2 3\n'))).toEqual([{ verb: 'changed', text: '2 cells changed' }])
  })

  it('lays a workbook’s cells out by sheet and reference, before and after', () => {
    expect(cellRows(parseOfficePatch(bookPatch))).toEqual([{ sheet: 'Sheet1', cell: 'B1', before: '40000', after: '52000', verb: 'changed' }])
    expect(cellRows(parseOfficePatch('@@ added cell; after sheet "Q3 plan" @@\n+ Q3 plan!5:5 (C5) C5 =SUM(C1:C4) → 10\n'))).toEqual([{ sheet: 'Q3 plan', cell: 'C5', before: undefined, after: '=SUM(C1:C4) → 10', verb: 'added' }])
    expect(cellRows(parseOfficePatch(planPatch))).toEqual([])
  })

  it('says a workbook’s cells and charts in words, not as the file holds them', () => {
    const p = parseOfficePatch(chartBookPatch)
    expect(cellRows(p).map((r) => [r.cell, r.before, r.after])).toEqual([
      ['D1', undefined, 'Total'],
      ['D2', undefined, '=B2*C2 → not worked out yet'],
      ['B3', '25 (as a number)', '25 (as text)'],
    ])
    expect(chartRows(p)).toEqual([{ verb: 'added', text: 'Added a column chart “Plants sold” of Sheet1!B1, Sheet1!A2:A4, Sheet1!B2:B4, on Sheet1' }])
  })
})
