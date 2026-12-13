import { describe, expect, it } from 'vitest'
import { columns, offsets, parsePatch, sideBySide, visibleAt, wrappedLines } from './diff'

describe('wrapping lines', () => {
  it('counts columns with tabs opening to the next stop', () => {
    expect(columns('abc')).toBe(3)
    expect(columns('\tx')).toBe(5)
    expect(columns('ab\tx')).toBe(5)
    expect(columns('')).toBe(0)
  })

  it('gives every line at least one row, and a long one as many as it needs', () => {
    expect(wrappedLines('', 80)).toBe(1)
    expect(wrappedLines('x'.repeat(80), 80)).toBe(1)
    expect(wrappedLines('x'.repeat(81), 80)).toBe(2)
    expect(wrappedLines('x'.repeat(1000), 80)).toBe(13)
    expect(wrappedLines('x', 0)).toBe(1)
  })

  it('keeps a side-by-side row level: the taller half sets the height', () => {
    const lines = parsePatch('@@ -1,1 +1,1 @@\n-short\n+' + 'y'.repeat(200))
    const row = sideBySide(lines).find((r) => r.left && r.right)
    expect(row).toBeTruthy()
    const height = Math.max(wrappedLines(row?.left?.text ?? '', 40), wrappedLines(row?.right?.text ?? '', 40))
    expect(height).toBe(5)
    // Numbers belong to the first line of a row, whichever half is taller.
    expect(row?.left?.old).toBe(1)
    expect(row?.right?.new).toBe(1)
  })
})

describe('rows of different heights', () => {
  const heights = [22, 66, 22, 110, 22, 44]
  const at = offsets(heights)

  it('puts each row where the ones before it end', () => {
    expect(at).toEqual([0, 22, 88, 110, 220, 242, 286])
  })

  it('draws every row that is on screen', () => {
    for (let top = 0; top < 286; top += 7) {
      for (const height of [20, 60, 120]) {
        const [first, last] = visibleAt(at, top, height)
        expect(first).toBeGreaterThanOrEqual(0)
        expect(last).toBeLessThanOrEqual(heights.length)
        for (let i = 0; i < heights.length; i++) {
          const intersects = (at[i + 1] as number) > top && (at[i] as number) < top + height
          if (intersects) expect(i >= first && i < last).toBe(true)
        }
      }
    }
  })

  it('finds the rows of a very long file without walking it', () => {
    const many = offsets(Array.from({ length: 200_000 }, (_, i) => 22 * (1 + (i % 3))))
    const [first, last] = visibleAt(many, 4_000_000, 800)
    expect(last - first).toBeLessThan(200)
    expect(many[first] as number).toBeLessThanOrEqual(4_000_000)
  })

  it('is empty for no rows', () => {
    expect(visibleAt(offsets([]), 0, 600)).toEqual([0, 0])
  })
})
