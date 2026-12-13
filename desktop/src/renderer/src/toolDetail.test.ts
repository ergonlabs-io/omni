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

  it('keeps JSON for a tool it doesn’t know', () => {
    expect(toolDetail({}, { content: [1] }, 'mcp', 'mcp')!.rest).toContain('content')
    expect(toolDetail({}, { error: { code: 7 } }, 'x', 'toString')!.rest).toContain('code')
  })
})
