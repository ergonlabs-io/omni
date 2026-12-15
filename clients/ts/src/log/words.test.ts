import { describe, expect, it } from 'vitest'
import { deciderName, endedLabel, enforcementLabel, optionLabel, scopeLabel, sessionLabel, stateOf } from './words.js'

describe('words', () => {
  it('reads the daemon identity format', () => {
    expect(deciderName('5:phone:9f2')).toBe('phone')
    expect(deciderName('12:omni-desktop:abc')).toBe('you')
    expect(deciderName('omni-desktop')).toBe('you')
    expect(deciderName('20:omni-desktop-approve:abc')).toBe('you')
    expect(deciderName('tool')).toBe('tool')
    expect(deciderName('9:phone:x')).toBe('9:phone:x') // not the format after all
  })

  it('never shows a blank session name', () => {
    const title = (text: string, source: string) => ({ title: { text, source }, createdAtMs: 0 })
    expect(sessionLabel(title('', 'none'), 2 * 3600 * 1000)).toBe('Session, 2h ago')
    expect(sessionLabel(title('orders', 'name'))).toBe('orders')
  })

  it('falls back to the raw value for what it does not know', () => {
    expect(optionLabel('vendor:defer')).toBe('vendor:defer')
    expect(enforcementLabel('vendor:vm')).toBe('vendor:vm')
    expect(scopeLabel('vendor:vm')).toBe('vendor:vm')
    expect(endedLabel('vendor:why')).toBe('the turn ended')
    expect(stateOf({ state: 'vendor:paused' }).word).toBe('vendor:paused')
  })

  it('explains when a new message ended a request', () => {
    expect(endedLabel('cut_off')).toBe('a new message cut it off')
  })

  it('never presents agent enforcement as a boundary', () => {
    expect(enforcementLabel('agent')).toBe('folders not enforced')
  })

  it('puts a stuck writer above the session state', () => {
    expect(stateOf({ state: 'running', stuckWriter: { pid: 1 } }).word).toBe('Not responding')
  })
})
