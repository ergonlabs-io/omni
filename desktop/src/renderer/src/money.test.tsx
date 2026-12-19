import { initial, type Item, type LogState, type Session } from '@ergonlabs/omni-client'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { costWords, todaySpend, treeSpend, turnCost } from './money'
import { Home } from './Home'

const session = (id: string, spend?: Session['spend'], over: Partial<Session> = {}): Session =>
  ({ id, name: id, kind: 'native', state: 'idle', folders: [], parent: null, spend, lastActivityAtMs: Date.now(), createdAtMs: 0, lastSeq: 0, title: { text: id, source: 'name' }, ...over }) as Session

describe('costWords', () => {
  it('rounds to what a person reads', () => {
    expect(costWords(0.00002)).toBe('less than 1¢')
    expect(costWords(0.0249)).toBe('about 2¢')
    expect(costWords(0.996)).toBe('about $1.00')
    expect(costWords(12.3456)).toBe('about $12.35')
  })
  it('says nothing for no figure', () => {
    for (const none of [undefined, null, 0]) expect(costWords(none)).toBeUndefined()
  })
})

describe('spend across sessions', () => {
  const child = session('b', { usd: 0.02, todayUsd: 0.02 }, { parent: { session: 'a', toolCallId: 't' } })

  it('counts a session with its subtasks', () => {
    const top = session('a', { usd: 0.01, todayUsd: 0.01 })
    expect(treeSpend(top, [top, child])).toBeCloseTo(0.03)
  })
  it('has no figure if a part has none', () => {
    const top = session('a', {})
    expect(treeSpend(top, [top, child])).toBeUndefined()
    expect(todaySpend([top, child])).toBeUndefined()
  })
  it('leaves out what was last touched before today', () => {
    const old = session('a', { usd: 5, todayUsd: 5 }, { lastActivityAtMs: Date.now() - 48 * 3600_000 })
    expect(todaySpend([old, child])).toBeCloseTo(0.02)
  })
  it('shows today on home, and nothing when it is unknown', () => {
    const show = (spend: Session['spend']) => renderToStaticMarkup(<Home items={[{ id: 'a', session: session('a', spend), project: 'p', failed: false }]} onOpen={() => {}} onNew={() => {}} />)
    expect(show({ usd: 0.02, todayUsd: 0.02 })).toContain('cost about 2¢ so far')
    expect(show({})).not.toContain('cost')
    expect(show(undefined)).not.toContain('cost')
  })
})

describe('turnCost', () => {
  const log = (items: object[]): LogState => ({ ...initial(session('a')), rows: items.map((item, i) => ({ item: item as Item, seq: i, firstSeen: i, emittedAtMs: 0, turn: 1, startedEarlier: false })) })
  const usage = (amount?: number) => ({ id: `u${amount}`, kind: 'usage', scope: 'model_call', cost: amount === undefined ? undefined : { amount, currency: 'USD', basis: 'list_price' } })

  it('adds up the calls of one turn', () => {
    expect(turnCost(log([usage(0.01), usage(0.02)]), 1)).toBeCloseTo(0.03)
  })
  it('has no figure with an unpriced call, or a subtask', () => {
    expect(turnCost(log([usage(0.01), usage()]), 1)).toBeUndefined()
    expect(turnCost(log([usage(0.01), { id: 'c', kind: 'child_session' }]), 1)).toBeUndefined()
  })
})

describe('the Details panel', () => {
  it('says what the session has cost so far', async () => {
    const { Inspector } = await import('./Inspector')
    const render = (spend: Session['spend']) => {
      const s = session('a', spend, { folderEnforcement: 'sandbox' })
      return renderToStaticMarkup(<Inspector session={s} project="shop-api" log={initial(s)} files={[]} />)
    }
    expect(render({ usd: 0.0236, todayUsd: 0.0236 })).toContain('About 2¢ so far')
    expect(render({ usd: 0.0001, todayUsd: 0.0001 })).toContain('Less than 1¢ so far')
    expect(render({})).not.toContain('so far')
    expect(render(undefined)).not.toContain(' so far')
  })
})
