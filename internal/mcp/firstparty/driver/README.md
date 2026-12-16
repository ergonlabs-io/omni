# The browser driver bundle

The browser server runs on Node and the `playwright-core` library. Both
come from this folder's pins, never from npm at run time. This file is for whoever
changes a pin, including in a hurry for a security fix.

## What is pinned

Everything is in [pins.json](pins.json), compiled into omni:

| Pin | What it holds | Where it was checked |
|---|---|---|
| `node` | Version, publish date, a `.tar.gz` URL and SHA-256 per platform | Hashes from Node's `SHASUMS256.txt`. The build checks the date against Node's release index |
| `npm` | The registry, its signing key set with expiries, and each package's version and publish time | Keys from `registry.npmjs.org/-/npm/v1/keys`. Pinned, never fetched at build time |
| [package-lock.json](package-lock.json) | The exact tarball and sha512 of each package | Written by `npm install --package-lock-only --ignore-scripts` |
| `chrome_for_testing` | omni's own Chrome, which on macOS is the only browser that keeps cookies under an OS key: version, publish date, `security_fix`, Playwright revision, URL, SHA-256 and size per platform | A Stable Chrome for Testing inside `system_chrome`. Bytes from Google's `chrome-for-testing-public` bucket, checked against its MD5 headers. The date is the object's `timeCreated` there |
| `system_chrome` | The Chrome or Edge major versions the pinned Playwright may drive | See below |
| `bundle` | Per platform: the manifest hash, which is what the daemon checks, and the archive's hash and size | Written by the build |

The bundle is `bin/node`, Node's licence, `node_modules/playwright-core` and the
servers that run on it, from [server/](server/): so far `server/browser.js`, the
browser server, and under `LICENSES/` the licence texts [licences.json](licences.json) names
for what the packages don't carry themselves, such as the notices of a compiled WASM file. A package
or a compiled file with no text fails the build; a text listed there as `missing` is reported by
the build and fails `TestBundleLicencesHaveNoGaps`. It has no npm, no `.bin` links and no `@playwright/mcp`. A change to
a server is a change to the bundle, so it needs `make browser-driver PINS=write` like
any other: the build takes the server from this build's own copy. A manifest at its root lists
every file with its SHA-256, size and whether it runs. The manifest's hash is the
pin.

## Building

```sh
make browser-driver
```

This needs the network and Go. It never runs npm, so no package's install script
can run. It:

1. Holds `package.json` and the lockfile to the pins. Versions must be exact, every
   package must come from the pinned registry with a sha512, and none may be marked
   as having an install script, a link or a nested copy.
2. Checks each package's registry signature over `name@version:integrity` with the
   pinned key set, and its publish time against `pins.json`. A key must have no expiry
   or expire strictly after that pinned publish time. Unknown keys never count.
3. Applies the cooldown. A release younger than `cooldown_days` (7) is refused,
   unless its `security_fix` names the advisory it fixes. This holds for Node too.
4. Downloads each tarball and Node archive, and uses it only if its hash matches.
5. Lays out each platform's bundle, writes the manifest, and packs a tar.gz whose
   bytes depend only on its contents.
6. Fails if a manifest hash differs from `pins.json`. A build from the same pins
   gives the same hashes, so this catches drift.

The builder, signature verifier and launch-time manifest verifier are shared with
the separate [document-engine bundle](../documentengine/README.md). Its npm pins and
archives are independent; it uses exactly this Node pin.

Output goes to `dist/browser-driver/`: one `browser-driver-<platform>.tar.gz` per
platform, plus the unpacked folders and a download cache.

## Where it goes

A bundle is installed at `~/.omni/servers/browser-driver/<first 16 of the manifest
hash>/`. `~/.omni` is on the sandbox floor, so no command in a session can read or
change it. Bundles for different pins sit side by side, so an update never writes
over the bundle in use.

Node isn't in the bundle. It is a bundle of its own, the Node runtime (`bin/node`
and `LICENSE.node`, at `~/.omni/servers/node-runtime/<hash>/`), pinned in
`pins.json` under `node.bundle`. The document engine runs on the same runtime and
pins the same one, which a test holds the two `pins.json` files to. It is installed
once, for both.

The CLI's tarball doesn't carry it. Each release carries the three archives,
`node-runtime-<os>-<arch>.tar.gz`, `browser-driver-<os>-<arch>.tar.gz` and
`document-engine-<os>-<arch>.tar.gz`, as assets (`make dist-bundles`). Package `bundles` delivers them in one of two ways:

- The desktop app carries its architecture's archives in
  `Contents/Resources/omni-bundles`, and the daemon installs any that are missing
  when it starts, with no network.
- `omni setup browser` (or `documents`) fetches the asset from the release of its
  own version, after naming the size and the URL and getting a yes. With no network,
  `--archive <file>` installs a copy that was downloaded elsewhere.

Either way, `Bundle.InstallArchive` checks the archive's size and SHA-256 against
`pins.json`'s `archive_sha256` before unpacking any of it. It then hands the archive
to `Bundle.Install`, which unpacks it to a staging folder, takes only files and
folders, checks them against the pinned manifest, and only then moves the bundle
into place. Where the archive came from doesn't matter.

When a pin changes, the new bundle installs beside the old one. The old one is
removed once no launch has used it for `nodebundle.RetireAfter` (7 days), because a
CLI and the desktop app at different versions can share one omni home.

Each launch then calls `Bundle.Stage`. It puts the Node runtime and the bundle into
the launch's own folder, with Node at `bin/node`, and checks both against their
manifests. It refuses anything changed, missing or added, and the launch runs the
copy.

Where the filesystem allows, a file is staged as a copy-on-write clone
(`clonefile` on APFS, `FICLONE` on btrfs and XFS), so a stage takes no space. The
clone is then read and hashed itself. A later write to the installed file gets new
blocks, so the clone stays what was hashed. Elsewhere the file is copied and hashed
as it is copied. A refusal reads like this:

> the browser driver: the bundle isn't the one this build of omni pins, so it
> won't run: it holds node_modules/x.js, which the pinned driver doesn't. Remove
> ~/.omni/servers/browser-driver/6783a5f588813712 and install the bundle again

## Changing a pin

1. Pick the version. Take a stable release of `playwright-core`, never an alpha,
   beta or `next`. Take an LTS Node line.
2. For `playwright-core`, update `package.json`, then rerun
   `npm install --package-lock-only --ignore-scripts` here. Copy the version and
   the registry's publish time (`npm view playwright-core time --json`) into
   `pins.json`.
3. For Node, copy the four `.tar.gz` hashes from `SHASUMS256.txt` for the release.
   Check that file's signature against the Node release keys first
   (`gpg --verify SHASUMS256.txt.asc`).
4. Re-pin `chrome_for_testing` to a Chrome for Testing Stable inside
   `system_chrome`. It needn't be the one `browsers.json` names, so a Chrome security
   release can be taken without a Playwright bump. Download each platform's zip from
   Google's bucket, hash it, and compare its MD5 with the `x-goog-hash` header. Set
   `published` to the zip's `timeCreated` in the bucket (the earliest of the
   platforms). The cooldown applies, with `security_fix` as the way around it. omni
   warns once the pin is 30 days old and stops keeping sign-ins in it at 90, so re-pin
   well before that: the weekly `pin-age` workflow fails once the pin is 30 days old.
   If `browsers.json` names a new Chromium, move `system_chrome` to centre on the new
   major.
5. Run `make browser-driver PINS=write`, then `make browser-driver` again. The
   second run must pass without changes.
6. Run `make check` and `make test-race`. Commit `pins.json`, the lockfile and
   `package.json` together. The next release builds the new archives and carries them
   (`make dist-bundles`), and CI fails if a byte differs from the pins.

The registry key changes rarely. When npm rotates it, the build fails on the
signature. Take the new key set from the keys endpoint, check the rotation on npm's own
announcement, and pin every entry with its key ID, key type, scheme and expiry.
Retired keys verify only packages published before their expiry, as npm audit does.
The build never fetches that endpoint.

## Shipping a security fix

A fix can't wait out the cooldown, and the cooldown has a way around it on purpose:

1. Set `security_fix` on the release to the advisory's ID or URL, such as
   `GHSA-xxxx-xxxx-xxxx`. That is the only override. It sits in `pins.json`, so
   it is reviewed in the commit with the version it lets in.
2. Follow "Changing a pin". Every other check still applies: the lockfile, the
   signature, the hashes and the build reproducing.
3. Release omni. The new build pins a new manifest, so it looks in a new folder.
   The old bundle is never run again, and the next launch fetches the new one.
4. Clear `security_fix` at the next routine update.

The pin is compiled in, so a fix reaches people only in a new omni release. The
driver, Node and the browser are pinned as one set, so a fix to any of them ships
the same way.

## What isn't covered

- npm provenance attestations aren't checked. The TanStack malware carried valid
  provenance, so the pinned signature, hashes and cooldown carry the weight.
- A process of the same user outside any sandbox can change the bundle between a
  launch's check and Node opening a file. That's the limit package firstparty states.
- `system_chrome` is a judgment, not a measurement. The live browser tests have
  passed on majors 156 and 159 with `playwright-core` 1.64.1, whose own Chromium is
  156. Chrome ships a major about every four weeks, and Playwright follows. The
  range reaches one major behind Playwright's Chromium, and ahead only as far as a
  major the live tests passed on. To widen it, run the live tests
  (`make test-live`, with `make browser-driver` and `make document-engine` built)
  on the new Chrome, then raise `max_major`. That needs no `PINS=write`: the range
  is compiled into omni, not packed in the bundle. Outside it, the browser doesn't
  start, and the person is told whether to update Chrome or omni.
- An archive's hash depends on the builder packing it the same way every time,
  gzip included. If a Go upgrade changes gzip's output, `make browser-driver` fails
  until the pins are rewritten with `PINS=write`. That is a pin change like any
  other, even though the bundle's files are the same.
