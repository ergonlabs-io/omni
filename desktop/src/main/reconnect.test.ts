import { describe, expect, it } from 'vitest'
import { reconnecting } from './reconnect'

describe('reconnecting', () => {
  it('starts one next try however many ways a connection fails', async () => {
    const tries: (() => void)[] = []
    let runs = 0
    reconnecting(
      async (lost) => {
        runs++
        lost()
        lost()
        throw new Error('and the call failed too')
      },
      (again) => tries.push(again),
    )
    await new Promise((r) => setTimeout(r, 0))
    expect(runs).toBe(1)
    expect(tries).toHaveLength(1)
    tries[0]!()
    await new Promise((r) => setTimeout(r, 0))
    expect(runs).toBe(2)
    expect(tries).toHaveLength(2)
  })

  it('waits while the connection holds, and tries again once it is lost', async () => {
    const tries: (() => void)[] = []
    let lose: () => void = () => {}
    reconnecting(
      async (lost) => {
        lose = lost
      },
      (again) => tries.push(again),
    )
    await new Promise((r) => setTimeout(r, 0))
    expect(tries).toHaveLength(0)
    lose()
    lose()
    expect(tries).toHaveLength(1)
  })
})
