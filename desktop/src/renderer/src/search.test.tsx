import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import { display, type Entry, initial, type LogState, replay, type SearchHit } from '@ergonlabs/omni-client'
import { roster } from '../../fixtures/app'
import { behind, FAR, found, loadsBack, searchWords } from './found'
import { allUnlisted, Marked, paletteHits, searchOf } from './Palette'
import { DisplayRow } from './Rows'
import { FarMatch } from './SessionView'

let seq = 0
const entry = (item: Record<string, unknown>): Entry => ({ seq: ++seq, sessionId: 's', epoch: 1, emittedAtMs: seq, item: { v: 1, ...item } }) as unknown as Entry

const call = (id: string, toolKind: string, output: string) =>
  entry({ id, kind: 'tool_call', toolCallId: id, tool: toolKind === 'read' ? 'read' : 'bash', toolKind, title: `${id} title`, status: 'completed', rawOutput: { output } })

// Entries 1 to 7: a message, three reads that fold into one row, a command with its
// diff, and a todo, which the transcript doesn't draw.
const long = Array.from({ length: 400 }, (_, i) => `line ${i}`).join('\n') + '\nthe needle'
const entries = [
  entry({ id: 'msg', kind: 'user_message', source: 'human', content: [{ type: 'text', text: 'fix it' }] }),
  call('r1', 'read', 'first'),
  call('r2', 'read', 'second needle'),
  call('r3', 'read', 'third'),
  call('run', 'execute', long),
  entry({ id: 'diff', kind: 'diff', toolCallId: 'run', changes: [{ path: 'a', change: 'modify' }] }),
  entry({ id: 'todo', kind: 'todo', steps: [] }),
]
const log: LogState = replay(initial({ state: 'idle' }), entries)
const rows = display(log, 'normal')

const draw = (itemId: string) => {
  const at = found(rows, log, { itemId })!
  return renderToStaticMarkup(<DisplayRow display={rows[at.at]!} log={log} view="normal" tainted={false} state="idle" onDecide={() => {}} onTellWhy={() => {}} found={at.item} />)
}

describe('the row a search opens at', () => {
  it('is the entry’s own, or the one that shows it', () => {
    expect(found(rows, log, { itemId: 'msg' })).toEqual({ at: 0, item: 'msg' })
    expect(found(rows, log, { itemId: 'r2' })).toEqual({ at: 1, item: 'r2' })
    expect(found(rows, log, { itemId: 'diff' })).toEqual({ at: 2, item: 'run' })
    expect(found(rows, log, { itemId: 'todo' })).toEqual({ at: 2, item: 'run' })
    expect(found(rows, log, { itemId: 'nothing' })).toBeUndefined()
  })

  it('waits until the entry is loaded', () => {
    const later = { ...log, windowStart: 40 }
    expect(found(rows, later, { itemId: 'msg', seq: 3 })).toBeUndefined()
    expect(found(rows, later, { itemId: 'msg', seq: 41 })).toEqual({ at: 0, item: 'msg' })
  })

  it('starts open, past where long output is cut', () => {
    expect(draw('run')).toContain('the needle')
    expect(draw('r2')).toContain('second needle')
  })
})

const hit = (over: Partial<SearchHit>): SearchHit => ({ session: roster[0]!.session, atMs: 1, ...over }) as SearchHit

describe('search results in the palette', () => {
  const first = roster[0]!

  it('open the session at the matching entry, after names and actions', () => {
    const open = vi.fn()
    const list = paletteHits(['needle'], roster, [{ id: 'c', label: 'needle threading', run: () => {} }], [hit({ line: 'a needle', itemId: 'itm', seq: 9 })], open)
    expect(list.map((h) => h.group)).toEqual(['Actions', 'Said or done'])
    list[1]!.run()
    expect(open).toHaveBeenCalledWith(first.id, { itemId: 'itm', seq: 9 })
  })

  it('doesn’t list a session twice for its name alone', () => {
    const name = first.session.title?.text || first.session.name || ''
    const words = name.toLowerCase().split(/\s+/).filter(Boolean)
    const groups = (h: SearchHit) => paletteHits(words, roster, [], [h], () => {}).filter((x) => x.id.endsWith(first.id)).map((x) => x.group)
    expect(groups(hit({}))).toEqual(['Sessions'])
    expect(groups(hit({ line: name, itemId: 'itm' }))).toEqual(['Sessions', 'Said or done'])
  })

  it('leaves out a session that isn’t listed here', () => {
    const gone = hit({ session: { ...first.session, id: 'gone' }, line: 'a needle', itemId: 'itm' })
    expect(paletteHits(['needle'], roster, [], [gone], () => {})).toEqual([])
  })

  it('asks the daemon only for words it looks for', () => {
    expect(searchWords('a  Fix ? 税')).toEqual(['fix', '税'])
    expect(searchWords('a b')).toEqual([])
  })

  it('draws a line as text, with the words picked out', () => {
    const html = renderToStaticMarkup(<Marked text="<b>Invoice</b> (a+b) invoice" words={['invoice', '(a+b)']} />)
    expect(html).toBe('&lt;b&gt;<mark>Invoice</mark>&lt;/b&gt; <mark>(a+b)</mark> <mark>invoice</mark>')
  })
})

describe('a match far back', () => {
  it('is counted from what is loaded', () => {
    expect(behind(FAR + 100, { itemId: 'i', seq: 100 })).toBe(FAR)
    expect(behind(10, { itemId: 'i', seq: 100 })).toBe(0)
    expect(behind(10, undefined)).toBe(0)
  })

  it('is loaded unasked only when it is near', () => {
    expect([loadsBack(0, true), loadsBack(FAR, false), loadsBack(FAR + 1, false), loadsBack(FAR + 1, true)]).toEqual([false, true, false, true])
  })

  it('says so, and offers to load it', () => {
    const html = renderToStaticMarkup(<FarMatch far={{ entries: 12000, loading: false, load: () => {} }} offline={false} />)
    expect(html).toContain('12,000 entries before')
    expect(html).toContain('Load up to it')
    expect(renderToStaticMarkup(<FarMatch far={{ entries: 12000, loading: true, load: () => {} }} offline={false} />)).not.toContain('<button')
  })
})

describe('a search left behind', () => {
  it('is ended only while it is still being looked for', async () => {
    let answer = () => {}
    const call = vi.fn((params: { query: string; cancel?: boolean }) =>
      params.cancel ? Promise.resolve({ hits: [] }) : new Promise<{ hits: [] }>((done) => (answer = () => done({ hits: [] }))),
    )
    const search = searchOf(call)
    search.stop!()
    expect(call).not.toHaveBeenCalled()
    const asked = search('needle')
    search.stop!()
    expect(call).toHaveBeenLastCalledWith({ query: '', cancel: true })
    answer()
    await asked
    call.mockClear()
    search.stop!()
    expect(call).not.toHaveBeenCalled()
  })

  it('says when every match is in a session that isn’t listed', () => {
    const gone = hit({ session: { ...roster[0]!.session, id: 'gone' } })
    expect(allUnlisted([gone], roster)).toBe(true)
    expect(allUnlisted([gone, hit({})], roster)).toBe(false)
    expect(allUnlisted([], roster)).toBe(false)
  })
})
