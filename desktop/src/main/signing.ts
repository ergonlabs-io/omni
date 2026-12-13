// Who signed a copy of the app, and whether an update comes from the same hand. An
// update is only applied if it is signed by the Developer ID that signed the app already
// running, with the hardened runtime, and passes Gatekeeper. Everything here takes the
// output of macOS's own tools, so it can be tested without a Mac or a certificate.

export type Signature = {
  identifier?: string
  adhoc: boolean
  team?: string
  authorities: string[] // leaf first, as codesign lists them
  hardened: boolean
}

// parseSignature reads what `codesign -dv --verbose=4` prints.
export function parseSignature(output: string): Signature {
  const lines = output.split('\n').map((l) => l.trim())
  const value = (key: string) => lines.find((l) => l.startsWith(`${key}=`))?.slice(key.length + 1)
  const team = value('TeamIdentifier')
  return {
    identifier: value('Identifier'),
    adhoc: value('Signature') === 'adhoc',
    team: team && team !== 'not set' ? team : undefined,
    authorities: lines.filter((l) => l.startsWith('Authority=')).map((l) => l.slice('Authority='.length)),
    hardened: /flags=0x[0-9a-f]+\(([^)]*,)?runtime(,[^)]*)?\)/.test(output),
  }
}

// A Developer ID Application certificate from Apple, and not a self-signed or a
// development one, which Gatekeeper wouldn't accept anyway.
export function isDeveloperId(s: Signature): boolean {
  return (
    !s.adhoc &&
    s.team !== undefined &&
    s.authorities[0]?.startsWith('Developer ID Application:') === true &&
    s.authorities.includes('Developer ID Certification Authority') &&
    s.authorities.includes('Apple Root CA')
  )
}

// Why updates are off for this copy, or undefined when they can be on.
export function updatesOff(running: Signature): string | undefined {
  if (running.adhoc || running.team === undefined) {
    return 'This copy of omni is signed ad hoc, which is how a build made on one Mac is signed, so it can’t tell a real update from a fake one. Updates are off. To update, quit omni, then download the new version from the omni-desktop releases page and drag it to Applications. A signed build that updates itself comes in a later release.'
  }
  if (!isDeveloperId(running)) {
    return 'This copy of omni isn’t signed with a Developer ID certificate, so it can’t tell a real update from a fake one. Updates are off.'
  }
  return undefined
}

// sameDeveloper is undefined when the update was signed by who signed the running app,
// and the reason it wasn't otherwise.
export function sameDeveloper(running: Signature, update: Signature): string | undefined {
  if (!isDeveloperId(update)) return 'it isn’t signed with a Developer ID certificate'
  if (!update.hardened) return 'it isn’t built with the hardened runtime'
  if (update.identifier !== running.identifier) return `it is a different app (${update.identifier ?? 'no identifier'})`
  if (update.team !== running.team) return `it was signed by a different team (${update.team}, not ${running.team})`
  if (update.authorities[0] !== running.authorities[0]) return 'it was signed with a different certificate'
  return undefined
}

export type Run = (command: string, args: string[]) => Promise<{ ok: boolean; output: string }>

export type Unpacked = { app: string; remove(): Promise<void> }

export type VerifyDeps = {
  run: Run // output is stdout and stderr together, since codesign writes to stderr
  unpack(zip: string): Promise<Unpacked> // the app inside the update, in a scratch folder
  bundle: string // the running app
}

const SIDECAR = 'Contents/Resources/bin/omni'

// verifyUpdate unpacks a downloaded update and checks it, and returns the reason it
// can't be applied, or undefined when it can. Nothing in it is run.
export async function verifyUpdate(zip: string, version: string, deps: VerifyDeps): Promise<string | undefined> {
  const signed = async (path: string) => parseSignature((await deps.run('/usr/bin/codesign', ['-dv', '--verbose=4', path])).output)
  const running = await signed(deps.bundle)
  const off = updatesOff(running)
  if (off) return off

  let unpacked: Unpacked
  try {
    unpacked = await deps.unpack(zip)
  } catch (error) {
    return `it couldn’t be unpacked (${error instanceof Error ? error.message : String(error)})`
  }
  try {
    const sealed = await deps.run('/usr/bin/codesign', ['--verify', '--deep', '--strict', unpacked.app])
    if (!sealed.ok) return `its signature doesn’t hold (${sealed.output.trim().split('\n')[0]})`
    const wrong = sameDeveloper(running, await signed(unpacked.app))
    if (wrong) return wrong
    // The daemon inside it runs with the person's files, so it gets the same check.
    const daemon = sameDeveloper(running, await signed(`${unpacked.app}/${SIDECAR}`))
    if (daemon) return `the daemon inside it: ${daemon}`
    const gate = await deps.run('/usr/sbin/spctl', ['--assess', '--type', 'execute', unpacked.app])
    if (!gate.ok) return 'macOS would not open it (it isn’t notarized)'
    const plist = await deps.run('/usr/libexec/PlistBuddy', ['-c', 'Print :CFBundleShortVersionString', `${unpacked.app}/Contents/Info.plist`])
    if (!plist.ok || plist.output.trim() !== version) return `it says it is ${plist.output.trim() || 'no version'}, not ${version}`
    return undefined
  } finally {
    await unpacked.remove()
  }
}
