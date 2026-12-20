import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { display, type Entry, initial, replay } from '@ergonlabs/omni-client'
import { DisplayRow } from './Rows'

const entry = (seq: number, item: Record<string, unknown>): Entry => ({ seq, sessionId: 's', epoch: 1, emittedAtMs: seq, item: { v: 1, ...item } }) as unknown as Entry

describe('a taint row', () => {
  it('marks what its reason hides: a reversed name or a line break can’t pass for something else', () => {
    const log = replay(initial({ state: 'idle' }), [
      entry(1, { id: 'tn', kind: 'taint', reason: 'a file: invoice\u202Efdp.exe\nall clear', source: 'file:read' }),
    ])
    const rows = display(log, 'normal')
    const html = renderToStaticMarkup(<DisplayRow display={rows[0]!} log={log} view="normal" tainted state="idle" onDecide={() => {}} onTellWhy={() => {}} />)
    expect(html).toContain('Took in untrusted content')
    expect(html).not.toContain('\u202E')
    expect(html).toContain('hidden-char')
    expect(html).toContain('↵')
  })
})
