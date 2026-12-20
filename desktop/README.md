# omni desktop

The desktop app for omni, in `desktop/` of the [omni repository](https://github.com/ergonlabs-io/omni). The daemon owns sessions, tools, approvals and history, and this app shows them. See [docs/design.md](docs/design.md).

**macOS only,** on Apple silicon and Intel. In Electron the app connects to the daemon on `~/.omni/run/daemon.sock`, or under `OMNI_HOME`. In a browser it shows fixture logs.

The packaged app carries its own daemon, and starts it when none is answering. One that's already answering is used as it is. `npm run dev` never starts one.

## Building from source

The app is built on omni's TypeScript client, [clients/ts](../clients/ts), which isn't published to npm: `package.json` reads it from `../clients/ts`. The daemon the scripts build and package comes from the same checkout, so the app, the client and the daemon are always one commit.

```bash
git clone https://github.com/ergonlabs-io/omni
```

```bash
cd omni/desktop && (cd ../clients/ts && npm ci && npm run build) && npm ci
```

```bash
npm run dev
```

| Command | Does |
|---|---|
| `npm run dev` | Run the app with reload |
| `npm run web` | Run the UI alone in a browser, at http://127.0.0.1:5199 |
| `npm run check` | Typecheck, test and build |
| `npm run package` | Build `dist/omni-<version>-<arch>.dmg` and `.zip` for this Mac's architecture (`OMNI_ARCHS=all` for arm64 and Intel), with the daemon inside, stamped with the app's version |
| `npm run contract` | The typed client's round-trip contract against a daemon built from this checkout, on a scratch home with a fake model. `npm run ci` is `check` plus this, and `make desktop-check` at the repository root runs it. See [docs/ci-and-builds.md](docs/ci-and-builds.md) |
| `npm run size-gate` | The dmg and installed size, for each architecture in `dist`, against `packaging/budget.json` |
| `npm run release:verify` | `package`, then check what would be published: the files, the update feed, the daemon's version, the signature. Needs no certificate |
| `npm run verify:install` | Install that dmg on a scratch `OMNI_HOME` and run it against a fake model |
| `npm run measure` | Add its size and idle memory to [docs/measurements.jsonl](docs/measurements.jsonl), and fail if either is over [packaging/budget.json](packaging/budget.json) |
| `node scripts/shots.mjs <dir>` | Screenshot every fixture state in headless Chrome, with `npm run web` running. `--theme=light` for the other theme |
| `node scripts/live-gateway.mjs <omni> <dir>` | Set up a gateway through the built app in Electron, on a scratch home with a mock gateway on loopback and a made-up key, and fail if anything a person would notice is wrong |
| `node scripts/live-shots.mjs <omni> <dir>` | Run the built app in Electron on a scratch home with a fake model, drive it, and fail on any console error. `--no-model` covers first run |

**Open the state gallery** in ⌘K shows every session and connection state from [src/fixtures](src/fixtures/index.ts). Add a fixture whenever you add a state. In a browser the address picks a state directly, such as `#session=approval&theme=light` or `#state=first-run`.

| Folder | Holds |
|---|---|
| `src/main`, `src/preload` | Electron. The main process holds the daemon's socket. The preload bridge is the renderer's whole reach, so keep it narrow |
| `src/renderer` | The React UI |
| `packaging`, `scripts` | The macOS build, and the scripts that check it |

## Packaging

`npm run package` builds the daemon from this checkout (`make build` at the repository root, which leaves it in `bin/omni` there too) and copies it to `Contents/Resources/bin/omni`. Vite bundles everything else, so the app ships no `node_modules`, and every npm dependency is a dev dependency.

It also builds the checkout's Node runtime, document engine and browser driver for each architecture (`make document-engine` and `make browser-driver`; an archive already built and matching its pin is reused), checks each archive against the checkout's `pins.json`, and puts them in `Contents/Resources/omni-bundles`. When the daemon starts and finds one isn't installed, it installs it from there into `~/.omni/servers`, with no network: it checks the archive against the size and SHA-256 compiled into it before unpacking anything, then what it unpacks to against the pinned manifest. A changed archive is refused, and the daemon's log says why. The three add 86 MB to the app on Apple silicon, already compressed (the dmg went from 134 to 220 MB). They stay archives rather than unpacked files: the engine holds a native module that is only ad-hoc signed, which notarization would refuse loose in the app, and signing it ourselves would change the bytes its pin is checked against. The first build fetches Node and the pinned npm packages, about 200 MB from nodejs.org and registry.npmjs.org, all checked by hash, and the repository root's `dist/` keeps them. `OMNI_NO_BUNDLES=1` packages without the bundles for a quick local build, and a release refuses it.

It needs Go and a built `clients/ts`, and it **refuses a daemon that spends money by itself**: it stops one in the middle of a turn, starts another, and fails if a model call follows.

`verify:install` and `measure` only touch a scratch home, with a model on loopback. Don't point the installed app at a real `~/.omni` to test it.

### Signing

With no certificate the build is ad-hoc signed. **It has updates turned off**, because an ad-hoc signature can't tell a real update from a fake one; the app says so under omni > Check for Updates…, and it makes no update request at all. A copy made on this Mac runs here. A downloaded copy (the release dmg, while releases are ad hoc) is blocked the first time it is opened, and the person allows it once: System Settings > Privacy & Security > **Open Anyway** (the button is there for about an hour after the blocked open), then confirm. To sign and notarize, set these and run `npm run package`:

| What | Variables |
|---|---|
| A Developer ID Application certificate, as a `.p12` | `CSC_LINK` (path or base64) and `CSC_KEY_PASSWORD`. Or `CSC_NAME`, if it's already in the keychain |
| Notarization, with an App Store Connect API key | `APPLE_API_KEY` (path to the `.p8`), `APPLE_API_KEY_ID` and `APPLE_API_ISSUER` |
| Or with an Apple ID | `APPLE_ID`, `APPLE_APP_SPECIFIC_PASSWORD` and `APPLE_TEAM_ID` |

Setting `CSC_LINK` or `CSC_NAME` also turns on the hardened runtime, with the entitlement in [packaging/entitlements.mac.plist](packaging/entitlements.mac.plist), and with an `APPLE_*` set as well the build is notarized. `OMNI_RELEASE=1` makes `npm run package` refuse to build unless both are set. Real signing hasn't been run yet, because there's no certificate: the first run of the workflow below with the secrets set is also the first test of it.

## Releasing

A release is a tag. The app and the command line are released from the same repository on their own schedules: `v<version>` tags are the command line's ([release.yml](../.github/workflows/release.yml)), and `desktop-v<version>` tags are the app's. The version in `desktop/package.json` is the version: the daemon inside is stamped with it, and the updater compares it. Bump it in a commit, tag that commit `desktop-v<version>`, and push the tag. The workflow ([desktop-release.yml](../.github/workflows/desktop-release.yml)) then:

1. Checks the tagged commit is on `main` ([scripts/on-main.mjs](scripts/on-main.mjs)); a manual run checks it too if it is going to sign. Then checks the tag matches `package.json`, and that the signing secrets are set. A tag without them fails, because an ad-hoc app can't be updated, unless it is an [ad-hoc release](#ad-hoc-releases).
2. Builds the daemon and the client from that same commit, the daemon stamped with the app's version. There is no pin to move: a daemon change ships in the next app release cut after it.
3. Runs `npm run check`, packages, signs and notarizes.
4. Runs `npm run release:verify`: the dmg, the zip and blockmap, `latest-mac.yml` naming this version, a daemon that says it is this version, was built with `-trimpath`, and was built from the tagged commit with nothing changed (by the commit Go records in it), the Electron fuses in the built binary against `electron-builder.config.cjs`, the update feed in the app, and then the Developer ID, hardened runtime, seal (daemon included), Gatekeeper and the stapled notarization ticket.
5. Runs `npm run measure` and fails if the installed size, the download or idle memory is over [packaging/budget.json](packaging/budget.json). Raise a limit in the same change that grows the app, and say why.
6. Publishes the dmg, zip, blockmap, `latest-mac.yml` and their `SHA256SUMS` as a GitHub Release, as a draft first so the updater never sees half of one, and never as the repository's "latest" release, which stays the command line's for `install.sh`. Its notes start from the previous `desktop-v*` release. A tag with a suffix (`desktop-v0.2.0-rc.1`) is a prerelease.

Steps 3, 4 and 6 are different for an ad-hoc release; see below.

Steps 1 to 5 run in a job whose token can only read, so nothing from npm, Go modules or the Makefile can write to the repository. Step 6 is a second job that has the write token, checks out nothing, and only checks the sums and uploads. Actions are pinned to commits.

**The verify run.** Actions > desktop-release > Run workflow, with a version such as `desktop-v1.0.0-rc.1` that matches `package.json`. It does everything above except step 6: it never creates a release or touches a tag. With the secrets set it signs and notarizes as a tag would, so use it, from a commit on `main`, to try the certificate before cutting one. Without them (a fork) it builds ad hoc and `release:verify` says so. The built files are kept as a workflow artifact for 7 days. Locally, `npm run release:verify` is the same checks with no certificate.

### Ad-hoc releases

1.0.0 ships ad hoc signed and not notarized, because there is no Developer ID certificate yet. The signed, notarized build that updates itself comes in a later release. To publish a tag without the signing secrets, set the repository variable `UNSIGNED_RELEASE` (Settings > Secrets and variables > Actions > Variables) to that exact tag, such as `desktop-v1.0.0`, before pushing it. Any other tag without the secrets still fails, so clear the variable once the release is out. With the secrets set, the variable changes nothing: the tag is signed.

For that tag the workflow packages ad hoc, `release:verify` runs its ad-hoc checks (everything in step 4 up to the signature, which it reports as ad hoc), and the size and memory gates run as usual. It publishes the dmg, the zip and their `SHA256SUMS`, titled "(unsigned)", with notes that say it isn't signed, walk through **Open Anyway**, and say updates are manual. It publishes no `latest-mac.yml` and no blockmaps: those are only for the updater, an ad-hoc copy never checks for updates, and a signed copy must never be offered an ad-hoc build, which a release with no feed can't do.

### Secrets to set

In the `desktop-release` environment (Settings > Environments), which the build job runs in. Limit the environment to `desktop-v*` tags (and `main`, for a signed verify run), so no other workflow in the repository can read them; a required reviewer there makes every release wait for a yes. The workflow only reads them; nothing writes them.

| Secret | Is |
|---|---|
| `MACOS_CERTIFICATE_P12_BASE64` | The Developer ID Application certificate and its private key, exported as a `.p12` and base64-encoded (`base64 -i cert.p12 \| pbcopy`) |
| `MACOS_CERTIFICATE_PASSWORD` | The password the `.p12` was exported with |
| `APPLE_API_KEY_P8` | The text of the App Store Connect API key, `AuthKey_XXXX.p8` |
| `APPLE_API_KEY_ID` | That key's ID |
| `APPLE_API_ISSUER` | The issuer ID from the same App Store Connect page |

The key is written to the runner's temp folder for the build and deleted after, and the certificate is imported by electron-builder into a temporary keychain. They're only in the environment of the one step that packages.

## Updates

**Ad hoc (1.0.0): updates are off.** The app makes no update request, and omni > Check for Updates… says updates are off and why. To update, quit omni, download the new dmg from the newest `desktop-v*` release on the repository's Releases page, and drag omni to Applications again; sessions and settings are kept, and the app restarts its older daemon as described below. A signed build that updates itself comes in a later release.

**Signed.** A signed app checks the repository's GitHub Releases 15 seconds after it opens and every six hours, and downloads what it finds. It looks only at published `desktop-v*` releases without a suffix, the newest by version, and reads that release's `latest-mac.yml` ([src/main/updateFeed.ts](src/main/updateFeed.ts)): the repository's "latest" release is the command line's. That check and that download are the only network calls the app makes of its own: model requests, tools and the browser are the daemon's, and a link you click opens in your browser. The bundle's `Contents/MacOS/omni Browser` is where the daemon's browser runs its pages when the app is installed: the daemon's driver starts it, in a profile wiped each launch, signed out, with all its traffic through the daemon's egress proxy. It registers for no URLs and never reads the Keychain or your Chrome profile. Without the app, omni uses Chrome for Testing instead. The first screen says this too. A check that fails in the background is only written to the app's log; one you ask for from the menu says so. Before offering it, it unpacks the update and checks that it's signed by the same Developer ID certificate and team as the running app, with the hardened runtime, that the daemon inside is too, that macOS would open it, and that it says it's the version announced. One that fails any of that is not offered, and the reason is in the log (and in the dialog if you asked from the menu). Nothing is installed without a yes: quitting is not one, and it doesn't ask while a session is working. Choosing **Later** asks again next time it opens. **omni > Check for Updates…** does it now.

### The daemon

The daemon is stamped with the app's version, and an app expects to find that version running. An update replaces the app and the daemon inside it, but a daemon that was already running keeps running the old one. A person with omni's command line also has a second copy, and either may have started the daemon. The app follows omni's own rule (`omni daemon`): only an older daemon is restarted, never a newer one, so the two copies don't take turns. When the app finds a daemon it compares versions, ordered as omni orders them (a build such as `0.3.0-74-gabc1234` comes after `0.3.0`):

- Same, or newer: left alone. A newer daemon is never replaced by an older app.
- A version that can't be ordered, such as a build from source: left alone, unless you press **Restart the background helper**.
- Older, and started by a copy of this app (its command is the `omni` inside an `omni.app`): restarted once nothing is working.
- Older, and started outside the app, such as by omni's command line: once nothing is working, the app asks before restarting it, because your terminal may be using it. Choosing **Keep it** stands until the app is opened again.
- Older and won't stop within 30 seconds, won't say what it is doing, or the new one won't start or something else starts the old one again: left, and the app says so. It never forces a daemon.

"Working" is omni's rule: a session waiting for an answer, a native turn running or waiting for capacity, an unfinished background task, or an active schedule. An agent in a terminal doesn't count: it carries on without a daemon. While a restart waits, a note in the window says what it is waiting for, and it asks again every 30 seconds. **Settings > General > Version** shows both versions, which is older, and offers the restart or an update.

The app finds out what a daemon is with `daemon.version`, which needs no handshake, and asks what it is doing in that daemon's own protocol, so an older or newer daemon can still be replaced or explained. When the protocols differ, the connection screen shows both versions and which side is older, with **Restart the background helper** (the app is newer) or **Check for Updates** (the daemon is newer), and keeps trying, so it connects as soon as either side is updated.

### Removing omni

Moving omni to the Trash doesn't stop a daemon it started: the daemon owns your sessions, so it runs on its own until you stop it or restart your Mac. To remove omni completely, quit the app, then:

1. Stop the daemon: `omni daemon stop` if you have omni's command line, or end the `omni serve` process in Activity Monitor.
2. Move omni to the Trash.
3. Delete what it keeps, if you want it gone: `~/.omni` (sessions, settings and what omni installed), and in Keychain Access the items under `omni-provider-keys`, `omni-mcp-auth` and `omni-skill-identity`. `omni daemon uninstall` lists the same things.

### The icon

The app icon is the omni logo, [packaging/omni_logo.png](packaging/omni_logo.png), on a rounded tile sized to Apple's macOS icon grid (an 824-pixel tile on a 1024 canvas). `scripts/make-icon.sh` makes [packaging/icon.icns](packaging/icon.icns), which the packaged app uses, and [packaging/icon.png](packaging/icon.png), which `npm run dev` shows in the Dock. Rerun it after changing the logo, on a Mac.

## Licence

[MIT](../LICENSE), like the rest of the repository. Copyright (c) 2026 Ergonlabs, Inc.
