import { renderToStaticMarkup } from 'react-dom/server'
import { initial, replay } from '@ergonlabs/omni-client'
import { describe, expect, it } from 'vitest'
import { scenarios } from '../../fixtures'
import { Inspector } from './Inspector'
import { wrappedWhere } from './wrappedWhere'

const of = (id: string) => scenarios.find((s) => s.id === id)!

describe('where a wrapped agent is', () => {
  it.each([
    ['terminal', 'terminal'],
    ['wrapped', 'exited'],
    ['stuck', 'stuck'],
    ['wrapped-stopping', 'background'],
    ['everyday', undefined],
  ])('%s: %s', (id, where) => {
    expect(wrappedWhere(of(id).session)).toBe(where)
  })

  it('has the rail say Exited, not that it runs in a terminal', () => {
    const { session, entries } = of('wrapped')
    const html = renderToStaticMarkup(<Inspector session={session} project="shop-api" log={replay(initial(session), entries)} files={[]} />)
    expect(html).toContain('Exited')
    expect(html).not.toContain('Running in a terminal')
  })
})
