import { describe, expect, it } from 'vitest'
import { parseSignature, type Run, sameDeveloper, updatesOff, verifyUpdate } from './signing'

const signedBy = (team: string, name = 'Ergon Labs', id = 'io.ergonlabs.omni.desktop') => `Identifier=${id}
Format=app bundle with Mach-O thin (arm64)
CodeDirectory v=20500 size=1234 flags=0x10000(runtime) hashes=30+7 location=embedded
Authority=Developer ID Application: ${name} (${team})
Authority=Developer ID Certification Authority
Authority=Apple Root CA
TeamIdentifier=${team}
`
const adhoc = `Identifier=io.ergonlabs.omni.desktop
CodeDirectory v=20400 size=500 flags=0x2(adhoc) hashes=10+7 location=embedded
Signature=adhoc
TeamIdentifier=not set
`

describe('parseSignature', () => {
  it('reads a Developer ID signature', () => {
    const s = parseSignature(signedBy('ABCDE12345'))
    expect(s).toMatchObject({ team: 'ABCDE12345', adhoc: false, hardened: true, identifier: 'io.ergonlabs.omni.desktop' })
    expect(s.authorities[0]).toBe('Developer ID Application: Ergon Labs (ABCDE12345)')
  })
  it('reads an ad-hoc signature', () => {
    expect(parseSignature(adhoc)).toMatchObject({ adhoc: true, team: undefined, hardened: false })
  })
  it('finds the runtime flag among others', () => {
    expect(parseSignature('flags=0x10002(adhoc,runtime)').hardened).toBe(true)
  })
})

describe('updatesOff', () => {
  it('is off, and says why, for an ad-hoc build', () => {
    expect(updatesOff(parseSignature(adhoc))).toContain('signed ad hoc')
  })
  it('is off for a certificate that is not Developer ID', () => {
    const dev = signedBy('ABCDE12345').replace('Developer ID Application', 'Apple Development')
    expect(updatesOff(parseSignature(dev))).toContain('Developer ID')
  })
  it('is on for Developer ID', () => {
    expect(updatesOff(parseSignature(signedBy('ABCDE12345')))).toBeUndefined()
  })
})

describe('sameDeveloper', () => {
  const running = parseSignature(signedBy('ABCDE12345'))
  it('accepts the same team and certificate', () => {
    expect(sameDeveloper(running, parseSignature(signedBy('ABCDE12345')))).toBeUndefined()
  })
  it('refuses another team', () => {
    expect(sameDeveloper(running, parseSignature(signedBy('ZZZZZ99999', 'Someone Else')))).toContain('different team')
  })
  it('refuses another certificate from the same team', () => {
    expect(sameDeveloper(running, parseSignature(signedBy('ABCDE12345', 'Ergon Labs Two')))).toContain('different certificate')
  })
  it('refuses another app', () => {
    expect(sameDeveloper(running, parseSignature(signedBy('ABCDE12345', 'Ergon Labs', 'com.example.other')))).toContain('different app')
  })
  it('refuses an ad-hoc update', () => {
    expect(sameDeveloper(running, parseSignature(adhoc))).toContain('Developer ID')
  })
  it('refuses one without the hardened runtime', () => {
    expect(sameDeveloper(running, parseSignature(signedBy('ABCDE12345').replace('(runtime)', '(0x0)')))).toContain('hardened')
  })
})

describe('verifyUpdate', () => {
  function tools(over: { update?: string; daemon?: string; sealed?: boolean; gate?: boolean; version?: string } = {}) {
    const removed: string[] = []
    const run: Run = async (cmd, args) => {
      if (cmd.endsWith('codesign') && args[0] === '--verify') return { ok: over.sealed ?? true, output: 'a sealed resource is missing' }
      if (cmd.endsWith('codesign')) {
        const path = args.at(-1) as string
        if (path === '/Applications/omni.app') return { ok: true, output: signedBy('ABCDE12345') }
        if (path.endsWith('bin/omni')) return { ok: true, output: over.daemon ?? signedBy('ABCDE12345') }
        return { ok: true, output: over.update ?? signedBy('ABCDE12345') }
      }
      if (cmd.endsWith('spctl')) return { ok: over.gate ?? true, output: '' }
      return { ok: true, output: `${over.version ?? '0.2.0'}\n` }
    }
    return {
      removed,
      deps: {
        run,
        bundle: '/Applications/omni.app',
        unpack: async () => ({ app: '/scratch/omni.app', remove: async () => void removed.push('scratch') }),
      },
    }
  }

  it('accepts an update from the same hand', async () => {
    const t = tools()
    expect(await verifyUpdate('/u.zip', '0.2.0', t.deps)).toBeUndefined()
    expect(t.removed).toEqual(['scratch'])
  })
  it('refuses a different team, and cleans up', async () => {
    const t = tools({ update: signedBy('ZZZZZ99999', 'Someone Else') })
    expect(await verifyUpdate('/u.zip', '0.2.0', t.deps)).toContain('different team')
    expect(t.removed).toEqual(['scratch'])
  })
  it('refuses a daemon signed by someone else', async () => {
    const t = tools({ daemon: signedBy('ZZZZZ99999', 'Someone Else') })
    expect(await verifyUpdate('/u.zip', '0.2.0', t.deps)).toContain('daemon inside it')
  })
  it('refuses a broken seal', async () => {
    expect(await verifyUpdate('/u.zip', '0.2.0', tools({ sealed: false }).deps)).toContain('signature doesn’t hold')
  })
  it('refuses one that is not notarized', async () => {
    expect(await verifyUpdate('/u.zip', '0.2.0', tools({ gate: false }).deps)).toContain('notarized')
  })
  it('refuses a version that is not the one announced', async () => {
    expect(await verifyUpdate('/u.zip', '0.2.0', tools({ version: '0.1.5' }).deps)).toContain('not 0.2.0')
  })
})
