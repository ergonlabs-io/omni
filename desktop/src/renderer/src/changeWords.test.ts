import { describe, expect, it } from 'vitest'
import { changeSummary, moveGroups, moveLine } from './changeWords'

describe('change words', () => {
  it('sums up by what was done', () => {
    expect(changeSummary([{ path: 'a', change: 'delete' }])).toBe('Deleted 1 file')
    expect(changeSummary([{ path: 'b/a', change: 'move', from: 'a' }, { path: 'c', change: 'modify' }, { path: 'd', change: 'modify' }])).toBe('Moved 1 file and changed 2')
    expect(changeSummary([{ path: 'a', change: 'add' }, { path: 'b', change: 'delete' }, { path: 'c', change: 'modify' }])).toBe('Changed 1 file, made 1 and deleted 1')
  })

  it('groups moved files by where they went', () => {
    const groups = moveGroups([
      { path: 'Photos/a.jpg', change: 'move', from: 'a.jpg' },
      { path: 'Docs/b.pdf', change: 'move', from: 'b.pdf' },
      { path: 'Photos/c.jpg', change: 'move', from: 'c.jpg' },
    ])
    expect(groups.map(moveLine)).toEqual(['Moved 2 files to Photos', 'Moved 1 file to Docs'])
  })
})
