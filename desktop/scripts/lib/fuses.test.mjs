import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { afterAll, expect, it } from 'vitest'
import { wrongFuses } from './fuses.mjs'

const want = createRequire(import.meta.url)('../../electron-builder.config.cjs').electronFuses
const root = mkdtempSync(join(tmpdir(), 'fuses-'))
afterAll(() => rmSync(root, { recursive: true, force: true }))

// An .app holding only what the wire is read from: the marker, the wire's version, its
// length, and a byte for each fuse ('0' off, '1' on, 'r' removed).
function app(name, wire) {
  const dir = join(root, `${name}.app`, 'Contents/Frameworks/Electron Framework.framework')
  mkdirSync(dir, { recursive: true })
  writeFileSync(join(dir, 'Electron Framework'), Buffer.concat([Buffer.from('xxdL7pKGdnNz796PbbjQWNKmHXBZaB9tsX'), Buffer.from([1, wire.length]), Buffer.from(wire)]))
  return join(root, `${name}.app`)
}

it('passes a binary with the fuses the build asks for', async () => {
  expect(await wrongFuses(app('good', '00001100'), want)).toEqual([])
})

it('names each fuse that did not take', async () => {
  // As Electron comes: node modes on, asar unchecked, file:// privileged.
  const wrong = await wrongFuses(app('stock', '10110011'), want)
  expect(wrong).toContain('runAsNode is on, and should be off')
  expect(wrong).toContain('enableEmbeddedAsarIntegrityValidation is off, and should be on')
  // Every fuse the build sets differs from stock, except cookie encryption, which comes off
  // and is held off.
  expect(wrong).toHaveLength(Object.keys(want).length - 1)
  expect(want.enableCookieEncryption).toBe(false)
  expect(await wrongFuses(app('one', '00011100'), want)).toEqual(['enableNodeCliInspectArguments is on, and should be off'])
})

it('fails on what it cannot read', async () => {
  expect(await wrongFuses(app('short', '000011'), want)).toEqual(['grantFileProtocolExtraPrivileges is not there, and should be off'])
  expect(await wrongFuses(app('gone', '00001100'), {})).toEqual(['the build configuration names no fuses'])
  expect(await wrongFuses(app('new', '00001100'), { madeUp: false })).toEqual(['madeUp is not a fuse this check knows'])
  await expect(wrongFuses(app('bare', '').replace('bare', 'absent'), want)).rejects.toThrow()
})

it('asks for the hardening', () => {
  expect(want).toMatchObject({
    runAsNode: false,
    enableNodeOptionsEnvironmentVariable: false,
    enableNodeCliInspectArguments: false,
    enableEmbeddedAsarIntegrityValidation: true,
    onlyLoadAppFromAsar: true,
    grantFileProtocolExtraPrivileges: false,
  })
})
