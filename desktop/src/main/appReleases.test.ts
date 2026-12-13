import { describe, expect, it } from 'vitest'
import { RELEASES_OWNER, RELEASES_REPO, newestAppTag as pick } from './appReleases'

const FEED = 'latest-mac.yml'
const newestAppTag = (listed: unknown) => pick(listed, FEED)

const rel = (tag_name: string, more: { draft?: boolean; prerelease?: boolean; assets?: unknown } = {}) => ({
  tag_name,
  draft: false,
  prerelease: false,
  assets: [{ name: 'omni.dmg' }, { name: FEED }],
  ...more,
})

describe('newestAppTag', () => {
  it('takes the app’s newest release and never the command line’s', () => {
    expect(newestAppTag([rel('v1.4.0'), rel('desktop-v1.0.1'), rel('v1.3.0'), rel('desktop-v1.0.0')])).toBe('desktop-v1.0.1')
  })

  it('goes by version, not by the order GitHub lists them in', () => {
    expect(newestAppTag([rel('desktop-v1.0.9'), rel('desktop-v1.1.0'), rel('desktop-v1.0.10')])).toBe('desktop-v1.1.0')
    expect(newestAppTag([rel('desktop-v1.0.9'), rel('desktop-v1.0.10')])).toBe('desktop-v1.0.10')
  })

  it('skips drafts, prereleases and tags not shaped like an app release', () => {
    expect(
      newestAppTag([
        rel('desktop-v2.0.0', { draft: true }),
        rel('desktop-v1.9.0', { prerelease: true }),
        rel('desktop-v1.8.0-rc.1'),
        rel('desktop-v1.7'),
        rel('xdesktop-v1.6.0'),
        rel('desktop-v1.5.0 '),
        { tag_name: 'desktop-v1.4.0' },
        rel('desktop-v1.0.0'),
      ]),
    ).toBe('desktop-v1.0.0')
  })

  it('finds nothing in anything else', () => {
    expect(newestAppTag([])).toBeUndefined()
    expect(newestAppTag([rel('v1.0.0')])).toBeUndefined()
    expect(newestAppTag({ message: 'API rate limit exceeded' })).toBeUndefined()
    expect(newestAppTag(null)).toBeUndefined()
    expect(newestAppTag([null, 3, 'desktop-v1.0.0'])).toBeUndefined()
  })

  it('passes over a release with no update feed, such as an unsigned one', () => {
    expect(newestAppTag([rel('desktop-v1.1.0', { assets: [{ name: 'omni.dmg' }] }), rel('desktop-v1.0.0')])).toBe('desktop-v1.0.0')
    expect(newestAppTag([rel('desktop-v1.1.0', { assets: undefined })])).toBeUndefined()
  })

  it('looks only at omni’s own releases', () => {
    expect(`${RELEASES_OWNER}/${RELEASES_REPO}`).toBe('ergonlabs-io/omni')
  })
})
