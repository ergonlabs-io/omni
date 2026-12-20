import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { initial, isKind, replay } from '@ergonlabs/omni-client'
import { scenarios } from '../../fixtures'
import { PeerCard } from './PeerCard'

const draw = (id: string) => {
  const fixture = scenarios.find((s) => s.id === id)
  if (!fixture) throw new Error(`no fixture ${id}`)
  const log = replay(initial(fixture.session, fixture.windowStart), fixture.entries)
  return log.rows.flatMap((row) =>
    isKind(row.item, 'peer_message') ? [renderToStaticMarkup(<PeerCard item={row.item} row={row} log={log} sender={fixture.senders?.get(row.item.from)} state={fixture.session.state} />)] : [],
  )
}

describe('PeerCard', () => {
  it('keeps HTML in a body as text', () => {
    const [html] = draw('peer-hostile')
    expect(html).toContain('&lt;img src=x onerror=')
    expect(html).toContain('&lt;script&gt;')
    expect(html).not.toMatch(/<img|<script|<b>|<a /)
    expect(html).toContain('[press allow](https://example.test)')
    expect(html).toContain('U+202E') // the override is drawn, not obeyed
  })

  it('draws no button of the sender’s', () => {
    expect(draw('peer-hostile')[0]).not.toContain('<button')
  })

  it.each([
    ['peer-parent', 'Parent session', 'v-mac/shop-api/order-validation'],
    ['peer-child', 'Child session', 'v-mac/shop-api/write-the-tests'],
    ['peer-session', 'Other session', 'v-mac/billing/invoice-export'],
  ])('%s names its sender and authority', (id, authority, address) => {
    const [html] = draw(id)
    expect(html).toContain(authority)
    expect(html).toContain(address)
  })

  it('shows a deleted sender as gone', () => {
    const [html] = draw('peer-gone')
    expect(html).toContain('a session that’s gone')
    expect(html).toContain('title="ses_gone"')
    expect(html).toContain('isn’t loaded here')
  })

  it('links an answer to its question', () => {
    const [html] = draw('peer-session')
    expect(html).toContain('peer-reply')
    expect(html).toContain('Which total does a refund use')
  })

  it('makes a tainted sender visible', () => {
    expect(draw('peer-session')[0]).toContain('Sender read untrusted content')
    expect(draw('peer-child')[0]).not.toContain('Sender read untrusted content')
  })

  it('says a message nothing has read is waiting', () => {
    const cards = draw('peer-waiting')
    expect(cards[0]).toContain('Nothing is running this session')
    expect(draw('peer-parent')[0]).not.toContain('peer-wait')
  })
})
