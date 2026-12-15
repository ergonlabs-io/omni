import { mkdtempSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'
import { QUIT_NOTE, type QuitDeps, explainQuit, quitNoteSilenced, silenceQuitNote } from './quitNote'

const world = (over: Partial<QuitDeps> = {}, ticked = false) => {
  const log: string[] = []
  let silenced = false
  const deps: QuitDeps = {
    running: () => true,
    silenced: () => silenced,
    silence: () => {
      silenced = true
      log.push('silenced')
    },
    show: async () => {
      log.push('shown')
      return ticked
    },
    ...over,
  }
  return { deps, log }
}

describe('the quit note', () => {
  it('shows when a session is working', async () => {
    const w = world()
    expect(await explainQuit(w.deps)).toBe(true)
    expect(w.log).toEqual(['shown'])
  })

  it('shows again next time unless the box was ticked', async () => {
    const w = world()
    await explainQuit(w.deps)
    await explainQuit(w.deps)
    expect(w.log).toEqual(['shown', 'shown'])
  })

  it('stops showing once "don’t show again" is ticked', async () => {
    const w = world({}, true)
    await explainQuit(w.deps)
    expect(await explainQuit(w.deps)).toBe(false)
    expect(w.log).toEqual(['shown', 'silenced'])
  })

  it('says nothing when nothing is working', async () => {
    const w = world({ running: () => false })
    expect(await explainQuit(w.deps)).toBe(false)
    expect(w.log).toEqual([])
  })

  it('never throws, so a failing dialog or watcher cannot hold up the quit', async () => {
    expect(
      await explainQuit(world({ show: async () => { throw new Error('gone') } }).deps),
    ).toBe(false)
    expect(
      await explainQuit(world({ running: () => { throw new Error('no watcher') } }).deps),
    ).toBe(false)
  })

  it('says omni keeps working and the result is there on return', () => {
    expect(QUIT_NOTE.detail).toContain('carries on in the background')
    expect(QUIT_NOTE.detail).toContain('open omni again')
  })

  it('remembers the choice across launches; a damaged file means not silenced', () => {
    const dir = mkdtempSync(join(tmpdir(), 'omni-quit-'))
    expect(quitNoteSilenced(dir)).toBe(false)
    silenceQuitNote(dir)
    expect(quitNoteSilenced(dir)).toBe(true)
    writeFileSync(join(dir, 'quit-note.json'), '{nope')
    expect(quitNoteSilenced(dir)).toBe(false)
    expect(() => silenceQuitNote('/nonexistent/omni/folder')).not.toThrow()
  })
})
