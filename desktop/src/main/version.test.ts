import { describe, expect, it } from 'vitest'
import { compare } from './version'

describe('compare', () => {
  it('orders releases', () => {
    expect(compare('0.1.0', '0.1.0')).toBe('same')
    expect(compare('0.1.0', '0.2.0')).toBe('older')
    expect(compare('0.10.0', '0.9.0')).toBe('newer')
    expect(compare('v1.0.0', '1.0.0')).toBe('same')
  })
  it('puts a prerelease before its release', () => {
    expect(compare('0.2.0-rc.1', '0.2.0')).toBe('older')
    expect(compare('0.2.0', '0.2.0-rc.1')).toBe('newer')
    expect(compare('0.2.0-rc.2', '0.2.0-rc.10')).toBe('older')
  })
  it('reads a build from a checkout as after its tag, as omni does', () => {
    expect(compare('0.3.0-74-g0b2fdef-dirty', '0.3.0')).toBe('newer')
    expect(compare('0.3.0', '0.3.0-74-g0b2fdef')).toBe('older')
    expect(compare('0.3.0-rc.1', '0.3.0-2-g0b2fdef')).toBe('older')
    expect(compare('0.3.0-2-g0b2fdef', '0.3.0-74-g1234567')).toBe('older')
    expect(compare('0.3.0-74-g0b2fdef-dirty', '0.4.0')).toBe('older')
  })
  it('does not guess at anything else', () => {
    expect(compare('dev', '0.1.0')).toBe('unknown')
    expect(compare('', '0.1.0')).toBe('unknown')
  })
})
