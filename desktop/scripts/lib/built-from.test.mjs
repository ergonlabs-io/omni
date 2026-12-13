import { expect, it } from 'vitest'
import { notBuiltFrom } from './built-from.mjs'

const head = 'a'.repeat(40)
const m = (rev, modified) =>
  `omni: go1.26.0\n\tpath\tgithub.com/ergonlabs-io/omni/cmd/omni\n\tbuild\t-trimpath=true\n${rev ? `\tbuild\tvcs=git\n\tbuild\tvcs.revision=${rev}\n` : ''}${modified ? `\tbuild\tvcs.modified=${modified}\n` : ''}`

it('takes a daemon built from the commit, with nothing changed', () => {
  expect(notBuiltFrom(m(head, 'false'), head)).toBe('')
})

it('refuses one from another commit, or that records none', () => {
  expect(notBuiltFrom(m('b'.repeat(40), 'false'), head)).toContain('not aaaaaaaaaaaa')
  expect(notBuiltFrom(m('', ''), head)).toContain('records no commit')
  expect(notBuiltFrom(m(head.slice(0, 12), 'false'), head)).toContain('not aaaa')
})

it('refuses a changed tree unless told it may', () => {
  expect(notBuiltFrom(m(head, 'true'), head)).toContain('changes not in that commit')
  expect(notBuiltFrom(m(head, ''), head)).toContain('changes not in that commit')
  expect(notBuiltFrom(m(head, 'true'), head, { dirtyOk: true })).toBe('')
})
