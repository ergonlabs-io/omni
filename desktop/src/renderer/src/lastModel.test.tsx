import { initial, replay } from '@ergonlabs/omni-client'
import { describe, expect, it } from 'vitest'
import { scenarios } from '../../fixtures'
import { lastModel } from './lastModel'

const fixture = scenarios.find((s) => s.id === 'everyday')!
const log = replay(initial(fixture.session), fixture.entries)

describe('lastModel', () => {
  it('is what the last turn ran on, whatever the session was made with', () => {
    expect(lastModel(log, '')).toBe('claude-sonnet-5')
    expect(lastModel(log, 'an-older-default')).toBe('claude-sonnet-5')
  })

  it('is the session’s own before any turn has said', () => {
    expect(lastModel(initial(fixture.session), 'local-model')).toBe('local-model')
    expect(lastModel(initial(fixture.session), '')).toBeUndefined()
  })
})
