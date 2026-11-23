import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import { KNOWN_KINDS } from './items.js'

// Kinds the daemon writes that no client shows, so the union leaves them to
// UnknownItem and the reducer hides them. Adding a kind here is a decision.
const LEFT_OUT = ['model_call', 'model_output', 'context_prefix']

describe('item kinds', () => {
  it('know every kind the daemon can write, bar the ones deliberately left out', () => {
    const schema = JSON.parse(readFileSync(new URL('../../../internal/daemon/api/schema.json', import.meta.url), 'utf8'))
    const kinds: string[] = schema.$defs.Item.allOf.map(
      (c: { if: { properties: { kind: { const: string } } } }) => c.if.properties.kind.const,
    )
    expect(kinds.length).toBeGreaterThan(20)
    const missing = kinds.filter((k) => !KNOWN_KINDS.includes(k) && !LEFT_OUT.includes(k))
    expect(missing, 'kinds in schema.json that items.ts lacks').toEqual([])
    expect(KNOWN_KINDS).toContain('activity')
    expect(KNOWN_KINDS).toContain('tombstone')
  })
})
