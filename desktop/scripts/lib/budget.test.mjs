import { describe, expect, it } from 'vitest'
import { overBudget, report } from './budget.mjs'

const budget = { dmgMB: 150, installMB: 350, idleMB: 400, daemonIdleMB: 40 }
const line = { dmgMB: 120, appMB: 290, idle: { warmSessions: { appMB: 300, daemonMB: 14 } } }

describe('overBudget', () => {
  it('passes a build inside every limit', () => {
    expect(overBudget(line, budget).filter((r) => r.over)).toEqual([])
  })
  it('fails the one that is over, and only that one', () => {
    const over = overBudget({ ...line, dmgMB: 151 }, budget).filter((r) => r.over)
    expect(over.map((r) => r.key)).toEqual(['dmgMB'])
  })
  it('adds the app and the daemon for idle memory', () => {
    const over = overBudget({ ...line, idle: { warmSessions: { appMB: 390, daemonMB: 11 } } }, budget).filter((r) => r.over)
    expect(over.map((r) => r.key)).toEqual(['idleMB'])
  })
  it('counts a missing measurement as over', () => {
    expect(overBudget({ dmgMB: 1, appMB: 1 }, budget).filter((r) => r.over).map((r) => r.key)).toEqual(['idleMB', 'daemonIdleMB'])
  })
  it('refuses a budget it can’t read', () => {
    expect(() => overBudget(line, { ...budget, bogus: 1 })).toThrow('bogus')
    expect(() => overBudget(line, { dmgMB: 150 })).toThrow('no limit')
    expect(() => overBudget(line, { ...budget, dmgMB: '150' })).toThrow('number')
  })
  it('says which limit and by how much', () => {
    const text = report(overBudget({ ...line, dmgMB: 165 }, budget))
    expect(text).toContain('OVER download (dmg): 165 MB is 15 MB (10%) over the limit of 150 MB')
    expect(text).toContain('ok   installed app')
  })
  it('can check only the size limits, for a runner that can’t measure memory', () => {
    const rows = overBudget({ dmgMB: 151, appMB: 200 }, budget, { only: ['dmgMB', 'installMB'] })
    expect(rows.map((r) => [r.key, r.over])).toEqual([['dmgMB', true], ['installMB', false]])
  })
})
