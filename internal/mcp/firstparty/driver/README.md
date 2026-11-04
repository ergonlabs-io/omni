# The browser driver bundle

The browser server (BR-06) runs on Node and the `playwright-core` library. Both
come from this folder's pins, never from npm at run time. This file is for whoever
changes a pin, including in a hurry for a security fix.

## What is pinned

Everything is in [pins.json](pins.json), compiled into omni:

| Pin | What it holds | Where it was checked |
|---|---|---|
| `node` | Version, publish date, a `.tar.gz` URL and SHA-256 per platform | Hashes from Node's `SHASUMS256.txt`. The build checks the date against Node's release index |
| `npm` | The registry, its signing key set with expiries, and each package's version and publish time | Keys from `registry.npmjs.org/-/npm/v1/keys`. Pinned, never fetched at build time |
| [package-lock.json](package-lock.json) | The exact tarball and sha512 of each package | Written by `npm install --package-lock-only --ignore-scripts` |
| `chrome_for_testing` | The fallback browser: version, Playwright revision, URL, SHA-256 and size per platform | Version from the bundled `playwright-core/browsers.json`. Bytes from Google's `chrome-for-testing-public` bucket. Its MD5 headers and the Playwright CDN's agreed |
| `system_chrome` | The Chrome or Edge major versions the pinned Playwright may drive | See below |
| `bundle` | Per platform: the manifest hash, which is what the daemon checks, and the archive's hash and size | Written by the build |

The bundle is `bin/node`, Node's licence, `node_modules/playwright-core` and the
servers that run on it, from [server/](server/): so far `server/browser.js`, the
browser server. It has no npm, no `.bin` links and no `@playwright/mcp`. A change to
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

The base install doesn't carry it. On first use the bundle is fetched and handed to
`Bundle.Install`. That unpacks it to a staging folder, takes only files and
folders, checks it against the pin and only then moves it into place. Where the
archive came from doesn't matter, because it is checked by what it unpacks to.

Each launch then calls `Bundle.Stage`, which copies the bundle into the launch's
own folder, checks every byte as it copies, and refuses anything changed, missing
or added. The launch runs the copy. A refusal reads like this:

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
4. If `browsers.json` in the new `playwright-core` names a new Chromium, re-pin
   `chrome_for_testing`. Download each platform's zip from Google's bucket, hash it,
   and compare its MD5 with the `x-goog-hash` header. Move `system_chrome` to
   centre on the new major.
5. Run `make browser-driver PINS=write`, then `make browser-driver` again. The
   second run must pass without changes.
6. Run `make check` and `make test-race`. Commit `pins.json`, the lockfile and
   `package.json` together. Publish the new archives wherever first use fetches them.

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
- `system_chrome` is a judgment, not a measurement. BR-04 tested only major 156.
  Chrome ships a major about every four weeks, and Playwright follows. The range
  allows one major behind the tested one and two ahead, to cover automatic updates
  between releases of omni. Outside it, the browser server should use the fallback.
- Fetching on first use needs a place to publish archives. GitHub is paused, so
  that URL and the download aren't wired yet. `Install` takes any reader.
