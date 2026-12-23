import { describe, expect, it } from 'vitest'
import { spawnSync } from 'node:child_process'
import { backstop, BACKSTOP, NOTE_GRACE_MS, QUIT_GRACE_MS, quitWatchdog } from './quitWatchdog'

describe('quitWatchdog', () => {
  it('leaves when the countdown ends, once armed', () => {
    const calls: Array<[() => void, number]> = []
    let left = 0
    const w = quitWatchdog(() => left++, { set: (fn, ms) => void calls.push([fn, ms]) })
    expect(w.armed).toBe(false)
    expect(w.arm()).toBe(true)
    expect(calls.map((c) => c[1])).toEqual([QUIT_GRACE_MS])
    expect(left).toBe(0)
    calls[0]![0]()
    expect(left).toBe(1)
  })

  it('a quit that goes ahead after a note shortens the wait, and nothing lengthens it', () => {
    const calls: number[] = []
    let t = 0
    const w = quitWatchdog(() => {}, { set: (_fn, ms) => void calls.push(ms) }, () => t)
    expect(w.arm(NOTE_GRACE_MS)).toBe(true)
    t = 10_000 // the person answers after ten seconds
    expect(w.arm()).toBe(true)
    expect(w.arm(NOTE_GRACE_MS)).toBe(false)
    expect(calls).toEqual([NOTE_GRACE_MS, QUIT_GRACE_MS])
  })

  it('a quit that was called off counts down no more, and the next one does', () => {
    let cancelled = 0
    const calls: number[] = []
    const w = quitWatchdog(() => {}, { set: (_fn, ms) => (calls.push(ms), () => void cancelled++) }, () => 0)
    w.arm(NOTE_GRACE_MS)
    w.disarm()
    expect([cancelled, w.armed]).toEqual([1, false])
    expect(w.arm(NOTE_GRACE_MS)).toBe(true)
    expect(calls).toEqual([NOTE_GRACE_MS, NOTE_GRACE_MS])
  })

  it('stops the backstop it started', () => {
    let killed = 0
    backstop(() => ({ unref() {}, kill: () => killed++ }), 1, '/x', 5)()
    expect(killed).toBe(1)
  })

  it('the backstop passes its numbers as arguments and ends only the same program', () => {
    const seen: string[][] = []
    backstop((_c, args) => (seen.push(args), { unref() {} }), 123, '/Applications/omni.app/Contents/MacOS/omni', 35.2)
    expect(seen[0]).toEqual(['-c', BACKSTOP, 'sh', '123', '/Applications/omni.app/Contents/MacOS/omni', '36'])
    expect(BACKSTOP).not.toMatch(/123|omni\.app/)
  })

  it('the backstop script leaves a program that has already gone alone', () => {
    const r = spawnSync('/bin/sh', ['-c', BACKSTOP, 'sh', '2147483000', '/nowhere', '5'], { timeout: 4000 })
    expect(r.status).toBe(0)
  })

  it('the backstop script leaves a different program with that id alone', () => {
    // This test's own process is running, but is not "/nowhere", so it must survive.
    const r = spawnSync('/bin/sh', ['-c', BACKSTOP, 'sh', String(process.pid), '/nowhere-at-all', '1'], { timeout: 8000 })
    expect(r.status).toBe(0)
    expect(() => process.kill(process.pid, 0)).not.toThrow()
  })
})
