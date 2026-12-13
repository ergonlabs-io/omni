import { mkdtempSync, readFileSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'
import { CLOSE_NOTE, type CloseDeps, explain, markNoteSeen, needsNote, noteSeen } from './closeNote'

const world = (over: Partial<CloseDeps> = {}) => {
  const log: string[] = []
  let seen = false
  const deps: CloseDeps = {
    running: () => true,
    seen: () => seen,
    markSeen: () => {
      seen = true
      log.push('marked')
    },
    quitting: () => false,
    show: async () => {
      log.push('shown')
    },
    ...over,
  }
  return { deps, log }
}

describe('the first-close note', () => {
  it('explains once when the window closes with sessions running', async () => {
    const w = world()
    expect(await explain(w.deps)).toBe(true)
    expect(w.log).toEqual(['marked', 'shown'])
    expect(await explain(w.deps)).toBe(false)
    expect(await explain(w.deps)).toBe(false)
    expect(w.log).toEqual(['marked', 'shown'])
  })

  it('says nothing when nothing is running, and keeps its turn for the first time that matters', async () => {
    let running = false
    const w = world({ running: () => running })
    expect(await explain(w.deps)).toBe(false)
    expect(w.log).toEqual([])
    running = true
    expect(await explain(w.deps)).toBe(true)
  })

  it('says nothing when the app is quitting', async () => {
    const w = world({ quitting: () => true })
    expect(needsNote(w.deps)).toBe(false)
    expect(await explain(w.deps)).toBe(false)
    expect(w.log).toEqual([])
  })

  it('is marked before it is shown, so a failing or killed dialog never shows it twice', async () => {
    const w = world({
      show: async () => {
        throw new Error('window gone')
      },
    })
    expect(await explain(w.deps)).toBe(true)
    expect(await explain(w.deps)).toBe(false)
    expect(w.log).toEqual(['marked'])
  })

  it('says that the daemon keeps them running, and how to quit', () => {
    expect(CLOSE_NOTE.detail).toContain('keeps going in the background')
    expect(CLOSE_NOTE.detail).toContain('Quit omni')
    expect(CLOSE_NOTE.detail).toContain('⌘Q')
    expect(CLOSE_NOTE.detail).toContain('only see this once')
  })

  it('remembers across launches, and a damaged file means it was not seen', () => {
    const dir = mkdtempSync(join(tmpdir(), 'omni-close-'))
    expect(noteSeen(dir)).toBe(false)
    markNoteSeen(dir)
    expect(noteSeen(dir)).toBe(true)
    expect(JSON.parse(readFileSync(join(dir, 'first-close.json'), 'utf8')).shown).toBe(true)
    writeFileSync(join(dir, 'first-close.json'), '{nope')
    expect(noteSeen(dir)).toBe(false)
  })

  it('does not fail when it cannot write', () => {
    expect(() => markNoteSeen('/nonexistent/omni/folder')).not.toThrow()
  })
})
