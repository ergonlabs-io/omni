// The size and memory budget (packaging/budget.json) against one measurement line from
// scripts/measure.mjs. No I/O, so budget.test.mjs can cover it.

// Each limit is a number of MB and where in a measurement line to find what it limits.
const MEASURES = {
  dmgMB: { what: 'download (dmg)', get: (m) => m.dmgMB },
  installMB: { what: 'installed app, with its daemon', get: (m) => m.appMB },
  idleMB: { what: 'idle memory, app and daemon, 5 warm sessions', get: (m) => m.idle?.warmSessions && m.idle.warmSessions.appMB + m.idle.warmSessions.daemonMB },
  daemonIdleMB: { what: 'idle memory, daemon alone, 5 warm sessions', get: (m) => m.idle?.warmSessions?.daemonMB },
}

// overBudget returns one row per limit: the value, the limit, and whether it is over. A
// measure that is missing counts as over, because a budget nobody can read is no budget.
export function overBudget(line, budget, { only } = {}) {
  const rows = []
  for (const [key, limit] of Object.entries(budget)) {
    if (key.startsWith('_') || (only && !only.includes(key))) continue
    const measure = MEASURES[key]
    if (!measure) throw new Error(`budget.json has "${key}", which measure.mjs doesn't measure`)
    if (typeof limit !== 'number' || !(limit > 0)) throw new Error(`budget.json "${key}" has to be a number of MB above zero`)
    const value = measure.get(line)
    rows.push({ key, what: measure.what, limit, value, over: typeof value !== 'number' || Number.isNaN(value) || value > limit })
  }
  for (const key of Object.keys(MEASURES)) {
    if (!(key in budget)) throw new Error(`budget.json has no limit for "${key}"`)
  }
  return rows
}

const round = (n) => Math.round(n * 10) / 10

// One line per limit. An over one says by how much, so a failed run says what to look at.
export function report(rows) {
  return rows
    .map((r) => {
      if (!r.over) return `ok   ${r.what}: ${r.value} MB (limit ${r.limit})`
      if (typeof r.value !== 'number' || Number.isNaN(r.value)) return `OVER ${r.what}: not measured (limit ${r.limit} MB), and an unread budget counts as over`
      return `OVER ${r.what}: ${r.value} MB is ${round(r.value - r.limit)} MB (${round(((r.value - r.limit) / r.limit) * 100)}%) over the limit of ${r.limit} MB`
    })
    .join('\n')
}
