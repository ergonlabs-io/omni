import { createHash } from 'node:crypto'
import { mkdirSync, mkdtempSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'
import { archiveName, builtArchive, mismatch, pinned, platformOf } from './bundles.mjs'

function fakeOmni(pins) {
  const omni = mkdtempSync(join(tmpdir(), 'omni-'))
  for (const [dir, content] of Object.entries(pins)) {
    mkdirSync(join(omni, dir), { recursive: true })
    writeFileSync(join(omni, dir, 'pins.json'), JSON.stringify(content))
  }
  return omni
}

describe('bundles', () => {
  it('names archives as omni builds and releases them', () => {
    expect(platformOf('arm64')).toBe('darwin-arm64')
    expect(platformOf('x64')).toBe('darwin-amd64')
    expect(archiveName('document-engine', 'x64')).toBe('document-engine-darwin-amd64.tar.gz')
    expect(builtArchive('/o', 'browser-driver', 'arm64')).toBe('/o/dist/browser-driver/browser-driver-darwin-arm64.tar.gz')
    expect(builtArchive('/o', 'node-runtime', 'arm64')).toBe('/o/dist/browser-driver/node-runtime-darwin-arm64.tar.gz')
  })

  it('reads the pin, and refuses an archive that is not it', async () => {
    const body = Buffer.from('the archive')
    const sha256 = createHash('sha256').update(body).digest('hex')
    const omni = fakeOmni({
      'internal/mcp/firstparty/documentengine': { bundle: { 'darwin-arm64': { archive_sha256: sha256, archive_size: body.length } } },
      'internal/mcp/firstparty/driver': { bundle: {}, node: { bundle: { 'darwin-x64': {}, 'darwin-arm64': { archive_sha256: 'n', archive_size: 3 } } } },
    })
    const pin = pinned(omni, 'document-engine', 'arm64')
    expect(pin).toEqual({ sha256, size: body.length })
    expect(() => pinned(omni, 'browser-driver', 'arm64')).toThrow(/pins no browser-driver for darwin-arm64/)
    expect(pinned(omni, 'node-runtime', 'arm64')).toEqual({ sha256: 'n', size: 3 })

    const file = join(omni, 'a.tar.gz')
    expect(await mismatch(file, pin)).toMatch(/isn't there/)
    writeFileSync(file, body)
    expect(await mismatch(file, pin)).toBe('')
    writeFileSync(file, Buffer.from('the archivE'))
    expect(await mismatch(file, pin)).toMatch(/hashes to/)
    writeFileSync(file, Buffer.from('longer archive'))
    expect(await mismatch(file, pin)).toMatch(/bytes, and the pin is/)
  })
})
