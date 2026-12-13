import { expect, it } from 'vitest'
import { why } from './why.mjs'

it('says something for anything that was thrown', () => {
  expect(why(new Error('no sentinel'))).toBe('no sentinel')
  for (const thrown of [new Error(''), new Error(), '', undefined, null, 0]) expect(why(thrown)).toBeTruthy()
})
