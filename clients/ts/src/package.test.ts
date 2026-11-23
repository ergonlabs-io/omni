import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'

describe('package', () => {
  it('carries the licence of the repository it is published from', () => {
    const root = readFileSync(new URL('../../../LICENSE', import.meta.url), 'utf8')
    const pkg = JSON.parse(readFileSync(new URL('../package.json', import.meta.url), 'utf8'))
    expect(root.startsWith('MIT License')).toBe(true) // update the id below if the repo changes licence
    expect(pkg.license).toBe('MIT')
  })
})
