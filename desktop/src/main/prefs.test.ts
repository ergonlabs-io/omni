import { mkdtempSync, readdirSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import type { Roster } from '@ergonlabs/omni-client'
import { describe, expect, it } from 'vitest'
import { anyRunning, badgeCount, showsBanner } from './notifications'
import { cleanPrefs, DEFAULT_PREFS, wantsAwake } from './prefs'
import { loadPrefs, savePrefs } from './prefsFile'

const dir = () => mkdtempSync(join(tmpdir(), 'omni-prefs-'))

describe('prefs', () => {
  it('keeps what is valid and drops the rest', () => {
    expect(cleanPrefs(undefined)).toEqual(DEFAULT_PREFS)
    expect(cleanPrefs('nonsense')).toEqual(DEFAULT_PREFS)
    expect(cleanPrefs({ approvals: 'badge', sound: false })).toEqual({ ...DEFAULT_PREFS, approvals: 'badge', sound: false })
    expect(cleanPrefs({ approvals: 'loud', sound: 'yes', extra: 1 })).toEqual(DEFAULT_PREFS)
  })

  it('has no badge level for a finished turn', () => {
    expect(cleanPrefs({ finished: 'badge' }).finished).toBe(DEFAULT_PREFS.finished)
    expect(cleanPrefs({ finished: 'off' }).finished).toBe('off')
  })

  it('bounces off by default, and keeps awake on mains by default', () => {
    expect(DEFAULT_PREFS.bounce).toBe(false)
    expect(DEFAULT_PREFS.keepAwake).toBe(true)
  })

  it('survives a first run, a bad file and a round trip', () => {
    const file = join(dir(), 'prefs.json')
    expect(loadPrefs(file)).toEqual(DEFAULT_PREFS)
    writeFileSync(file, '{not json')
    expect(loadPrefs(file)).toEqual(DEFAULT_PREFS)
    const mine = { ...DEFAULT_PREFS, bounce: true, approvals: 'off' as const }
    savePrefs(file, mine)
    expect(loadPrefs(file)).toEqual(mine)
  })

  it('leaves no temporary file', () => {
    const d = dir()
    savePrefs(join(d, 'prefs.json'), DEFAULT_PREFS)
    expect(readdirSync(d)).toEqual(['prefs.json'])
  })
})

describe('keeping awake', () => {
  const on = DEFAULT_PREFS
  it('needs something running', () => expect(wantsAwake(false, on, false)).toBe(false))
  it('holds on mains', () => expect(wantsAwake(true, on, false)).toBe(true))
  it('lets go on battery unless asked', () => {
    expect(wantsAwake(true, on, true)).toBe(false)
    expect(wantsAwake(true, { ...on, keepAwakeOnBattery: true }, true)).toBe(true)
  })
  it('turned off is off everywhere', () => {
    expect(wantsAwake(true, { ...on, keepAwake: false, keepAwakeOnBattery: true }, false)).toBe(false)
  })
})

describe('notification levels', () => {
  const approval = { sessionId: 's', kind: 'approval' as const }
  const finished = { sessionId: 's', kind: 'finished' as const }
  const failed = { sessionId: 's', kind: 'failed' as const }

  it('sends each kind by its own setting', () => {
    expect(showsBanner(approval, DEFAULT_PREFS)).toBe(true)
    expect(showsBanner(approval, { ...DEFAULT_PREFS, approvals: 'badge' })).toBe(false)
    expect(showsBanner(approval, { ...DEFAULT_PREFS, approvals: 'off' })).toBe(false)
    expect(showsBanner(approval, { ...DEFAULT_PREFS, finished: 'off' })).toBe(true)
    expect(showsBanner(finished, { ...DEFAULT_PREFS, finished: 'off' })).toBe(false)
    expect(showsBanner(failed, { ...DEFAULT_PREFS, finished: 'off' })).toBe(false)
    expect(showsBanner(failed, { ...DEFAULT_PREFS, approvals: 'off' })).toBe(true)
  })

  const roster = { sessions: new Map(), approvals: new Map([['s', [{}, {}]]]) } as unknown as Roster

  it('counts approvals on the badge unless they are off', () => {
    expect(badgeCount(roster, DEFAULT_PREFS)).toBe(2)
    expect(badgeCount(roster, { ...DEFAULT_PREFS, approvals: 'badge' })).toBe(2)
    expect(badgeCount(roster, { ...DEFAULT_PREFS, approvals: 'off' })).toBe(0)
  })

  it('knows when something runs', () => {
    expect(anyRunning(roster)).toBe(false)
    expect(anyRunning({ ...roster, sessions: new Map([['s', { state: 'running' }]]) } as unknown as Roster)).toBe(true)
    expect(anyRunning({ ...roster, sessions: new Map([['s', { state: 'idle' }]]) } as unknown as Roster)).toBe(false)
  })
})
