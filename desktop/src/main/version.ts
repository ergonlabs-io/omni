// Versions as omni prints them: 0.3.0, or 0.3.0-rc.1, or a build from a checkout such as
// 0.3.0-74-g0b2fdef-dirty, which is 74 commits after 0.3.0. They are ordered as omni
// orders them (internal/daemon/lifecycle.go Older), so the app and the command line
// never disagree about which daemon is the older. No Electron here, so it can be tested.

export type Order = 'older' | 'same' | 'newer' | 'unknown'

// What git describe adds to a tag: the commits since it, and maybe -dirty.
const DESCRIBED = /^(?:(\d+)-g[0-9a-f]+(?:-dirty)?|dirty)$/

// past is how far after its tag a build from a checkout is, or undefined for anything else.
function past(pre: string | undefined): number | undefined {
  if (pre === undefined) return undefined
  const m = DESCRIBED.exec(pre)
  return m ? Number(m[1] ?? 0) : undefined
}

const PARSE = /^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$/

export function parse(text: string): { core: [number, number, number]; pre?: string } | undefined {
  const m = PARSE.exec(text.trim())
  if (!m) return undefined
  return { core: [Number(m[1]), Number(m[2]), Number(m[3])], pre: m[4] }
}

// compare says where `running` stands against `wanted`. A prerelease sorts before its
// release, as semver has it. Anything that doesn't parse, such as "dev", is unknown, and
// callers treat unknown as not safe to reason about.
export function compare(running: string, wanted: string): Order {
  const a = parse(running)
  const b = parse(wanted)
  if (!a || !b) return 'unknown'
  for (let i = 0; i < 3; i++) {
    const x = a.core[i] as number
    const y = b.core[i] as number
    if (x !== y) return x < y ? 'older' : 'newer'
  }
  if (a.pre === b.pre) return 'same'
  // A build from a checkout comes after its tag, and after any prerelease of it.
  const pa = past(a.pre)
  const pb = past(b.pre)
  if (pa !== undefined || pb !== undefined) {
    if (pa === undefined) return 'older'
    if (pb === undefined) return 'newer'
    return pa === pb ? 'same' : pa < pb ? 'older' : 'newer'
  }
  if (a.pre === undefined) return 'newer'
  if (b.pre === undefined) return 'older'
  // Two prereleases of one version: compare them part by part.
  const x = a.pre.split('.')
  const y = b.pre.split('.')
  for (let i = 0; i < Math.max(x.length, y.length); i++) {
    const p = x[i]
    const q = y[i]
    if (p === undefined) return 'older'
    if (q === undefined) return 'newer'
    if (p === q) continue
    const np = /^\d+$/.test(p)
    const nq = /^\d+$/.test(q)
    if (np && nq) return Number(p) < Number(q) ? 'older' : 'newer'
    if (np !== nq) return np ? 'older' : 'newer'
    return p < q ? 'older' : 'newer'
  }
  return 'same'
}
