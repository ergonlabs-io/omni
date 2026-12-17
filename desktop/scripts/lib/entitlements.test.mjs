import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { expect, it } from 'vitest'
import { FORBIDDEN, forbiddenIn } from './entitlements.mjs'

const plist = readFileSync(join(import.meta.dirname, '../../packaging/entitlements.mac.plist'), 'utf8')

it('signs the app with none of the entitlements that let another program in', () => {
  expect(forbiddenIn(plist)).toEqual([])
})

it('names each one it finds', () => {
  const debuggable = plist.replace('</dict>', '<key>com.apple.security.get-task-allow</key><true/>\n</dict>')
  expect(forbiddenIn(debuggable)).toEqual(['com.apple.security.get-task-allow'])
  expect(FORBIDDEN).toContain('com.apple.security.cs.disable-library-validation')
  expect(FORBIDDEN).toContain('com.apple.security.cs.allow-dyld-environment-variables')
})
