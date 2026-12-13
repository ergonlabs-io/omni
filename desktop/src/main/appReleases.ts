// Which GitHub release is the app's newest. The app and omni's command line are released
// from one repository: the command line from v* tags, and it keeps the repository's
// "latest" release, which omni's install.sh resolves; the app from desktop-v* tags. So
// the updater can't take "latest": it picks the app's own releases out of the list.

export const RELEASES_OWNER = 'ergonlabs-io'
export const RELEASES_REPO = 'omni'

// A finished app release: no prerelease suffix, which the app never updates to.
const APP_TAG = /^desktop-v(\d+)\.(\d+)\.(\d+)$/

export interface ListedRelease {
  tag_name?: unknown
  draft?: unknown
  prerelease?: unknown
  assets?: unknown
}

// The highest-versioned published app release in a page of GitHub's release list that
// carries the update feed, or undefined if there is none. By version rather than by list
// order, which is by date, so a fix to an older line published later is never taken for
// the newest. A release with no feed (an unsigned one, say) is passed over, so it can't
// stop the updater from finding the signed release below it.
export function newestAppTag(listed: unknown, feedFile: string): string | undefined {
  if (!Array.isArray(listed)) return undefined
  let best: { tag: string; v: number[] } | undefined
  for (const r of listed as ListedRelease[]) {
    if (!r || typeof r !== 'object' || r.draft !== false || r.prerelease !== false || typeof r.tag_name !== 'string') continue
    const m = APP_TAG.exec(r.tag_name)
    if (!m || !hasAsset(r.assets, feedFile)) continue
    const v = [Number(m[1]), Number(m[2]), Number(m[3])]
    if (!best || newer(v, best.v)) best = { tag: r.tag_name, v }
  }
  return best?.tag
}

function hasAsset(assets: unknown, name: string): boolean {
  return Array.isArray(assets) && assets.some((a) => !!a && typeof a === 'object' && (a as { name?: unknown }).name === name)
}

function newer(a: number[], b: number[]): boolean {
  for (let i = 0; i < a.length; i++) {
    const x = a[i] ?? 0
    const y = b[i] ?? 0
    if (x !== y) return x > y
  }
  return false
}
