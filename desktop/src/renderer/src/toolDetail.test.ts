import { describe, expect, it } from 'vitest'
import { toolDetail } from './toolDetail'

const rejected = {
  status: 'rejected',
  error: { code: 'not_read', message: 'the session was restarted, and a file read before that has to be read again; nothing was applied', hint: 'Read it again, then redo the edit.', path: 'api/orders.go' },
}

describe('toolDetail', () => {
  it('says why an edit failed, with the hint, and draws no JSON', () => {
    const d = toolDetail({ path: 'api/orders.go' }, rejected, 'Edit api/orders.go', 'edit')!
    expect(d.problem).toBe('The session was restarted, and a file read before that has to be read again; nothing was applied. Read it again, then redo the edit.')
    expect(d.rest).toBeUndefined()
  })

  it('names the file when the title doesn’t', () => {
    expect(toolDetail({}, rejected, 'edit', 'edit')!.problem).toMatch(/^api\/orders\.go: the session was restarted/)
  })

  it('says something about a rejection that gave no reason', () => {
    expect(toolDetail({}, { status: 'rejected' }, 'edit', 'edit')).toEqual({ problem: 'The edit was rejected, and nothing was changed.', facts: [] })
  })

  it('has nothing to open for an edit that went through', () => {
    expect(toolDetail({}, { status: 'applied', files: [{ path: 'a.go', change: 'modify' }], anchors: '1:ab' }, 'Edit a.go', 'edit')).toBeUndefined()
  })

  it.each([
    ['read', { path: 'a.go', content: 'package a', startLine: 1, endLine: 1, totalLines: 1 }, 'package a'],
    ['search', { matches: 'a.go:1:package a' }, 'a.go:1:package a'],
    ['spawn', { session: 'ses_1', status: 'completed', summary: 'Done.' }, 'Done.'],
  ])('reads %s’s output as text', (tool, output, text) => {
    expect(toolDetail({}, output, tool, tool)).toMatchObject({ text })
    expect(toolDetail({}, output, tool, tool)!.rest).toBeUndefined()
  })

  it('has no JSON for a message that was sent', () => {
    expect(toolDetail({ to: 'parent', text: 'hi' }, { id: 'msg_1', to: 'ses_1', urgent: false }, 'message parent: hi', 'message')).toBeUndefined()
  })

  it('keeps a field a known tool grew later', () => {
    expect(toolDetail({}, { matches: 'x', ranked: true }, 'search', 'search')!.rest).toContain('ranked')
  })

  it('says a file can be taken back from the Trash only once it is there', () => {
    const moved = toolDetail({ paths: ['groceries.txt'] }, { status: 'applied', message: 'Moved 1 file to the Trash.', trashed: [{ path: 'groceries.txt', trash: '/x' }] }, 'groceries.txt', 'trash')!
    expect(moved.note).toBe('Moved “groceries.txt” to the Trash. You can take it back from the Trash, or by putting this turn back.')
    expect(moved.problem).toBeUndefined()
    expect(moved.rest).toBeUndefined()
    const failed = toolDetail({ paths: ['groceries.txt'] }, { status: 'rejected', message: 'Nothing was moved to the Trash.', failed: [{ path: 'groceries.txt', why: 'not permitted' }] }, 'groceries.txt', 'trash')!
    expect(failed.note).toBeUndefined()
    expect(failed.problem).toBe('This file couldn’t be moved to the Trash, and is still where it was: “groceries.txt”: not permitted')
    const some = toolDetail({}, { status: 'partial', trashed: [{ path: 'a' }, { path: 'b' }], failed: [{ path: 'c', why: 'busy' }, { path: 'd', why: '' }] }, 'a and 3 more', 'trash')!
    expect(some.note).toContain('Moved 2 files to the Trash. You can take them back')
    expect(some.problem).toBe('These files couldn’t be moved to the Trash, and are still where they were: “c”: busy; “d”')
    const refused = toolDetail({}, { status: 'rejected', message: 'missing.txt: no such file. Nothing was moved to the Trash.' }, 'missing.txt', 'trash')!
    expect(refused.problem).toBe('missing.txt: no such file. Nothing was moved to the Trash.')
    expect(refused.note).toBeUndefined()
  })

  it('says a file an edit deleted can be taken back from the Trash', () => {
    const one = toolDetail({ patch: '*** Delete File: old.txt' }, { status: 'applied', files: [{ path: 'old.txt', change: 'delete', trash: '/T/old.txt' }] }, 'old.txt', 'edit')!
    expect(one.note).toBe('Moved “old.txt” to the Trash. You can take it back from the Trash, or by putting this turn back.')
    const none = toolDetail({ patch: '*** Delete File: old.txt' }, { status: 'applied', files: [{ path: 'old.txt', change: 'delete' }] }, 'old.txt', 'edit')
    expect(none?.note ?? '').not.toContain('Trash')
  })

  it('keeps JSON for a tool it doesn’t know', () => {
    expect(toolDetail({}, { content: [1] }, 'mcp', 'mcp')!.rest).toContain('content')
    expect(toolDetail({}, { error: { code: 7 } }, 'x', 'toString')!.rest).toContain('code')
  })
})

describe('what a no told the agent', () => {
  it('leaves omni’s words to the agent out of the row, and keeps the rest', () => {
    const said = 'The person said no.'
    const out = `${said} A no is about what you were trying to do, not only this step: don't look for another way to do it. If the person said what to do instead, do that; if not, stop and tell them plainly what you couldn't do.`
    expect(toolDetail(undefined, out, 'browser_click')?.text).toBe(said)
    expect(toolDetail(undefined, { error: `${said} The person asked you to stop: don't try anything else, and don't look for another way to do this.` }, 'x')?.text).toBe(said)
    expect(toolDetail(undefined, 'A no is about it, from a page.', 'x')?.text).toBe('A no is about it, from a page.')
  })
  it('keeps the agent’s hint out of a bash row', () => {
    const d = toolDetail({ command: 'mv a b' }, { output: '', exitCode: 1, wallMs: 5, outputBytes: 0, note: 'It couldn’t change your files.', for_agent: 'write only in /scratch' }, 'mv a b', 'bash')
    expect(d?.note).toBe('It couldn’t change your files.')
    expect(d?.rest).toBeUndefined()
  })
})
