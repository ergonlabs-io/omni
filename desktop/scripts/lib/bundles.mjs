// The document engine and the browser driver: the pinned Node bundles the daemon opens
// Office files and drives a browser with. The app carries its architecture's archives in
// Contents/Resources/omni-bundles, and the daemon installs them into the omni home when
// it starts, with no network (omni's internal/mcp/firstparty/bundles). The daemon checks
// each archive against the size and SHA-256 compiled into it, and what it unpacks to
// against the pinned manifest; these checks here only stop a build that would ship the
// wrong ones.
import { createHash } from 'node:crypto'
import { createReadStream, existsSync, readFileSync, statSync } from 'node:fs'
import { join } from 'node:path'
import { goArch } from './archs.mjs'

// The Node runtime is Node alone, pinned once: both bundles run on it, and the daemon
// installs it once.
export const KINDS = ['node-runtime', 'document-engine', 'browser-driver']
// Where each kind's pins.json is, in an omni checkout, and where in it its bundle is.
const PINS = {
  'node-runtime': ['internal/mcp/firstparty/driver/pins.json', (p) => p.node?.bundle],
  'document-engine': ['internal/mcp/firstparty/documentengine/pins.json', (p) => p.bundle],
  'browser-driver': ['internal/mcp/firstparty/driver/pins.json', (p) => p.bundle],
}
// The make target that builds each. Either bundle's build makes the Node runtime too.
export const TARGET = { 'node-runtime': 'browser-driver', 'document-engine': 'document-engine', 'browser-driver': 'browser-driver' }
// Beside Contents/Resources/bin, where the daemon is: omni looks in ../omni-bundles from
// the folder its executable is in.
export const RESOURCE_DIR = 'omni-bundles'

export const platformOf = (arch) => `darwin-${goArch(arch)}`
export const archiveName = (kind, arch) => `${kind}-${platformOf(arch)}.tar.gz`
// Where omni's make document-engine and make browser-driver leave an archive.
export const builtArchive = (omni, kind, arch) => join(omni, 'dist', TARGET[kind], archiveName(kind, arch))

// The archive omni's checkout pins for this kind and architecture: { sha256, size }.
export function pinned(omni, kind, arch) {
  const [file, bundles] = PINS[kind]
  const built = bundles(JSON.parse(readFileSync(join(omni, file), 'utf8')))?.[platformOf(arch)]
  if (!built?.archive_sha256 || !built?.archive_size) throw new Error(`${file} pins no ${kind} for ${platformOf(arch)}`)
  return { sha256: built.archive_sha256, size: built.archive_size }
}

export async function sha256(path) {
  const hash = createHash('sha256')
  for await (const chunk of createReadStream(path)) hash.update(chunk)
  return hash.digest('hex')
}

// Why path isn't the pinned archive, or '' if it is.
export async function mismatch(path, pin) {
  if (!existsSync(path)) return `${path} isn't there`
  const size = statSync(path).size
  if (size !== pin.size) return `${path} is ${size} bytes, and the pin is ${pin.size}`
  const got = await sha256(path)
  if (got !== pin.sha256) return `${path} hashes to ${got}, and the pin is ${pin.sha256}`
  return ''
}

export const mb = (n) => `${(n / 1e6).toFixed(1)} MB`
