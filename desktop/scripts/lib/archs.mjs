// Which Mac architectures a script builds or checks. OMNI_ARCHS says: "host" (the default,
// this machine's), "arm64", "x64", "all", or a comma list such as "arm64,x64".
// Electron and Go both cross-build, so an Apple silicon Mac makes the Intel app too.
export const ALL = ['arm64', 'x64']
export const hostArch = process.arch === 'arm64' ? 'arm64' : 'x64'

export function archsFromEnv(value = process.env.OMNI_ARCHS) {
  const text = (value ?? 'host').trim() || 'host'
  const names = text === 'all' ? ALL : text.split(',').map((s) => s.trim())
  const archs = [...new Set(names.map((n) => (n === 'host' ? hostArch : n)))]
  for (const a of archs) if (!ALL.includes(a)) throw new Error(`OMNI_ARCHS has "${a}", and it has to be host, all, arm64 or x64`)
  return archs
}

// Go's name for an architecture.
export const goArch = (arch) => (arch === 'arm64' ? 'arm64' : 'amd64')
