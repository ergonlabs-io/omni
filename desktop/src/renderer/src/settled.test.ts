import { describe, expect, it } from 'vitest'
import { settled } from './Rows'

describe('settled', () => {
  it('splits streamed text where a paragraph ends, and loses nothing', () => {
    const text = 'One.\n\nTwo\nstill two.\n\n## Three\n\nFour'
    const parts = settled(text)
    expect(parts).toEqual(['One.\n\n', 'Two\nstill two.\n\n', '## Three\n\n', 'Four'])
    expect(parts.join('')).toBe(text)
  })

  it('keeps a code block whole, blank lines and all', () => {
    const text = 'Before\n\n```go\nfunc a() {}\n\nfunc b() {}\n```\n\nAfter'
    expect(settled(text)).toEqual(['Before\n\n', '```go\nfunc a() {}\n\nfunc b() {}\n```\n\n', 'After'])
  })

  it('keeps a list together, even when its items are spread out', () => {
    const text = 'Steps:\n\n- one\n\n- two\n\n  more of two\n\n1. three\n\nDone'
    expect(settled(text)).toEqual(['Steps:\n\n- one\n\n- two\n\n  more of two\n\n1. three\n\n', 'Done'])
  })

  it('leaves text with no break as it is', () => {
    expect(settled('')).toEqual([''])
    expect(settled('a reply that has only begun')).toEqual(['a reply that has only begun'])
  })
})
