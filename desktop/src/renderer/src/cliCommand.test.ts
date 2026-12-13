import { describe, expect, it } from 'vitest'
import { withCli } from './cliCommand'

describe('withCli', () => {
  const app = '/Applications/omni.app/Contents/Resources/bin/omni'
  it('names the app’s own omni, quoted, so an install with only the app can paste it', () => {
    expect(withCli('omni approve --session ses_1', app)).toBe(`'${app}' approve --session ses_1`)
  })
  it('quotes a path with spaces and quotes in it', () => {
    expect(withCli('omni approve', "/Users/a b/it's/omni.app/Contents/Resources/bin/omni")).toBe(`'/Users/a b/it'\\''s/omni.app/Contents/Resources/bin/omni' approve`)
  })
  it('leaves a command alone with no app omni, or one that isn’t omni’s', () => {
    expect(withCli('omni approve', undefined)).toBe('omni approve')
    expect(withCli('omnibus approve', app)).toBe('omnibus approve')
    expect(withCli('rm -rf / # omni approve', app)).toBe('rm -rf / # omni approve')
  })
})
