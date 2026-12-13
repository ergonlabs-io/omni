// The fuses are switches inside the Electron binary that electron-builder flips while
// packaging, as electron-builder.config.cjs says (electronFuses). Nothing about an app
// built without them looks or behaves differently, so they are read back from the
// binary: a builder that skipped the step would otherwise ship.
import { FuseV1Options, getCurrentFuseWire } from '@electron/fuses'

const ON = '1'.charCodeAt(0)
const OFF = '0'.charCodeAt(0)

// What differs between the fuses in an .app and the ones wanted, one line each; empty
// if they all took. want is keyed as electron-builder names them (runAsNode), which is
// @electron/fuses' name with a small first letter.
export async function wrongFuses(app, want) {
  const asked = Object.entries(want ?? {})
  if (!asked.length) return ['the build configuration names no fuses']
  const wire = await getCurrentFuseWire(app)
  return asked.flatMap(([name, on]) => {
    const at = FuseV1Options[name[0].toUpperCase() + name.slice(1)]
    if (at === undefined) return [`${name} is not a fuse this check knows`]
    const state = wire[at]
    if (state === (on ? ON : OFF)) return []
    const found = state === ON ? 'on' : state === OFF ? 'off' : 'not there'
    return [`${name} is ${found}, and should be ${on ? 'on' : 'off'}`]
  })
}
