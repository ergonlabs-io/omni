import { describe, expect, it } from 'vitest'
import { changeSummary, moveGroups, moveLine } from './changeWords'

describe('change words', () => {
  it('sums up by what was done', () => {
    expect(changeSummary([{ path: 'a', change: 'delete' }])).toBe('Deleted 1 file')
    expect(changeSummary([{ path: 'b/a', change: 'move', from: 'a' }, { path: 'c', change: 'modify' }, { path: 'd', change: 'modify' }])).toBe('Moved 1 file and changed 2')
    expect(changeSummary([{ path: 'a', change: 'add' }, { path: 'b', change: 'delete' }, { path: 'c', change: 'modify' }])).toBe('Changed 1 file, made 1 and deleted 1')
  })

  it('says copies were copied, not made', () => {
    expect(changeSummary([{ path: 'b.jpg', change: 'copy', from: 'a.jpg' }, { path: 'c.txt', change: 'add' }])).toBe('Made 1 file and copied 1')
    expect(changeSummary([{ path: 'b.jpg', change: 'copy', from: 'a.jpg' }])).toBe('Copied 1 file')
  })

  it('counts a file put back since as put back', () => {
    const files = [
      { path: 'a.txt', change: 'delete', putBack: true },
      { path: 'b.txt', change: 'delete', putBack: true },
      { path: 'c.txt', change: 'modify' },
    ]
    expect(changeSummary(files)).toBe('Changed 1 file and put back 2')
    expect(changeSummary(files.slice(0, 2))).toBe('Put back 2 files')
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
