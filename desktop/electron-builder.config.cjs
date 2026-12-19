// With no certificate this builds an ad-hoc signed app, which runs on the Mac that
// built it and has updates off. CSC_LINK or CSC_NAME turns real signing on, and
// notarization follows from the APPLE_* variables. The README lists exactly what to supply.
const signed = Boolean(process.env.CSC_LINK || process.env.CSC_NAME)
const apiKey = Boolean(process.env.APPLE_API_KEY && process.env.APPLE_API_KEY_ID && process.env.APPLE_API_ISSUER)
const appleId = Boolean(process.env.APPLE_ID && process.env.APPLE_APP_SPECIFIC_PASSWORD && process.env.APPLE_TEAM_ID)
const notarize = signed && (apiKey || appleId)
const { addHost } = require('./scripts/lib/browser-host.cjs')

module.exports = {
  appId: 'io.ergonlabs.omni.desktop',
  productName: 'omni',
  copyright: 'Copyright © 2026 Ergonlabs, Inc.',
  directories: { output: 'dist' },
  // This Mac's own Electron, so a build for this Mac downloads nothing. A build for the
  // other architecture (or both) takes electron-builder's download, which is cached.
  ...(process.env.OMNI_LOCAL_ELECTRON === '1' ? { electronDist: 'node_modules/electron/dist' } : {}),
  // Vite bundles everything, so nothing from node_modules ships.
  files: ['out/main/**', 'out/preload/**', 'out/renderer/**'],
  // The daemon, and beside it the document engine's and browser driver's archives for
  // this architecture, which the daemon installs into the omni home when it starts. They
  // are under the app's signature like everything else in Resources, and the daemon also
  // checks each against the hashes compiled into it. scripts/lib/bundles.mjs has why.
  extraResources: [
    { from: 'out/THIRD-PARTY-NOTICES', to: 'THIRD-PARTY-NOTICES' },
    { from: 'dist/sidecar/${arch}/omni', to: 'bin/omni' },
    { from: 'dist/sidecar/${arch}/LICENSE', to: 'bin/LICENSE' },
    { from: 'dist/sidecar/${arch}/THIRD_PARTY_NOTICES.md', to: 'bin/THIRD_PARTY_NOTICES.md' },
    { from: 'dist/bundles/${arch}', to: 'omni-bundles' },
  ],
  // electron-builder retains LICENSE.electron.txt and LICENSES.chromium.html in Resources.
  electronFuses: {
    runAsNode: false,
    enableNodeOptionsEnvironmentVariable: false,
    enableNodeCliInspectArguments: false,
    enableEmbeddedAsarIntegrityValidation: true,
    onlyLoadAppFromAsar: true,
    // The page is served from app://omni/ (src/main/appProtocol.ts), so file:// pages need
    // none of Electron's extra privileges.
    grantFileProtocolExtraPrivileges: false,
    // Off, and checked: with it on, omni Browser (which shares this framework) would key its
    // cookies with a Keychain item of the app's. Its profile keeps no sign-ins and is
    // emptied before every launch, so it needs no key and never asks the Keychain.
    enableCookieEncryption: false,
  },
  // packaging/icon.png is made from packaging/omni_logo.png on Apple's icon grid; the
  // README says how to remake both.
  icon: 'packaging/icon.png',
  // omni Browser, the Chromium the daemon's browser runs pages in, beside the app's own
  // binary, before anything is signed (scripts/lib/browser-host.cjs).
  afterPack: addHost,
  mac: {
    icon: 'packaging/icon.icns',
    // Productivity, not developer tools: the app is for people working on their own
    // documents, and Finder and Launchpad file it by this.
    category: 'public.app-category.productivity',
    // The dmg is what a person installs from. The zip is what the updater downloads.
    target: ['dmg', 'zip'],
    artifactName: 'omni-${version}-${arch}.${ext}',
    identity: signed ? undefined : '-',
    hardenedRuntime: signed,
    notarize,
    entitlements: 'packaging/entitlements.mac.plist',
    entitlementsInherit: 'packaging/entitlements.mac.plist',
  },
  dmg: { writeUpdateInfo: false },
  // What latest-mac.yml and app-update.yml are written for. Nothing is uploaded from here:
  // the release workflow publishes, and package.mjs always builds with --publish never. The
  // app looks for its updates among this repository's desktop-v* releases, not at its
  // "latest" one, which is the command line's (src/main/updateFeed.ts).
  publish: { provider: 'github', owner: 'ergonlabs-io', repo: 'omni', releaseType: 'release' },
}
