import { describe, expect, it } from 'vitest'
import { shortFolder } from './NewSession'

describe('New session’s folder', () => {
  it('is named by its last two folders, and short paths stay as they are', () => {
    expect(shortFolder('/Users/sam/Documents/Taxes 2026')).toBe('…/Documents/Taxes 2026')
    expect(shortFolder('/Users/sam')).toBe('/Users/sam')
  })
})
