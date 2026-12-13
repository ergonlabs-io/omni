import { Provider, type ResolvedUpdateFileInfo, type UpdateInfo } from 'electron-updater'
import { parseUpdateInfo, resolveFiles, type ProviderRuntimeOptions } from 'electron-updater/out/providers/Provider'
import { newestAppTag, RELEASES_OWNER, RELEASES_REPO } from './appReleases'

// Where the updater looks: the app's newest desktop-v* release (appReleases.ts says why
// not GitHub's "latest"), and that release's latest-mac.yml. Everything downloaded is
// named by that release's own tag. What it finds is still only offered once signing.ts
// has checked the downloaded app's signature, and installed only on a yes.
//
// The list comes from GitHub's API, which allows 60 unauthenticated requests an hour
// from one address; the app asks every six hours, and when the person asks.

interface FeedInfo extends UpdateInfo {
  tag: string
}

export class AppReleasesProvider extends Provider<FeedInfo> {
  // electron-updater constructs it as (options, updater, runtimeOptions); only the last is used.
  constructor(_options: unknown, _updater: unknown, runtimeOptions: ProviderRuntimeOptions) {
    super(runtimeOptions)
  }

  private download(tag: string): URL {
    return new URL(`https://github.com/${RELEASES_OWNER}/${RELEASES_REPO}/releases/download/${encodeURIComponent(tag)}/`)
  }

  async getLatestVersion(): Promise<FeedInfo> {
    const list = new URL(`https://api.github.com/repos/${RELEASES_OWNER}/${RELEASES_REPO}/releases?per_page=100`)
    const raw = await this.httpRequest(list, { Accept: 'application/vnd.github+json' })
    let listed: unknown
    try {
      listed = JSON.parse(raw ?? '')
    } catch {
      throw new Error(`the release list from ${list.href} isn't JSON`)
    }
    // The channel file is latest-mac.yml: the updater is not set to any channel of its own.
    const channelFile = `${this.getDefaultChannelName()}.yml`
    const tag = newestAppTag(listed, channelFile)
    if (!tag) throw new Error(`no published app release with ${channelFile} in ${list.href}`)
    const channelUrl = new URL(channelFile, this.download(tag))
    const info = parseUpdateInfo(await this.httpRequest(channelUrl), channelFile, channelUrl)
    return { ...info, tag }
  }

  resolveFiles(info: FeedInfo): ResolvedUpdateFileInfo[] {
    return resolveFiles(info, this.download(info.tag))
  }
}
