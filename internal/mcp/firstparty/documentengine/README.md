# The document engine bundle

The document engines come from this folder's pins, never from npm at run time.
They are a separate `document-engine` bundle, so documents need no Playwright or
Chrome-related code, and either bundle's npm pins can change on their own schedule.
The document worker in `internal/docs` stages it and runs it under the sandbox.
There is no tool or catalog entry yet.

## What is pinned

Everything is in [pins.json](pins.json), compiled into omni:

| Pin | What it holds | Where it was checked |
|---|---|---|
| `node` | Version, publish time, archive URL and SHA-256 per platform | Exactly the browser driver's Node pin; the build compares them and checks Node's release index |
| `npm.keys` | npm's complete signing key set, including expiries, key types and schemes | Copied from `https://registry.npmjs.org/-/npm/v1/keys`; never fetched by the builder |
| `npm.packages` | Every package's exact version, publish time and licence | npm registry metadata, checked again by the build and against the hashed tarball |
| `npm.overrides` | Each exact override and its reason | Must match `package.json`, the package pin, and every dependent's declared range |
| `npm.platform_packages` | The one canvas binary included for each platform | Explicit target selection, checked against the lockfile's OS and CPU constraints |
| [package-lock.json](package-lock.json) | Every exact version, registry tarball and sha512 | Written only by `npm install --package-lock-only --ignore-scripts` |
| `bundle` | Manifest SHA-256, archive SHA-256, compressed and unpacked byte sizes | Written by the shared builder |

The engines selected on 2026-11-04 are the newest stable releases at least seven
days old. Publish times are UTC:

| Package | Version | Published |
|---|---|---|
| `@betteroffice/agents` | 0.3.0 | 2026-10-27T11:28:02.630Z |
| `@betteroffice/docx` | 0.5.1 | 2026-10-27T11:31:17.122Z |
| `@betteroffice/xlsx` | 0.5.1 | 2026-10-27T11:28:12.309Z |
| `@betteroffice/pptx` | 0.5.1 | 2026-10-27T11:28:38.352Z |
| `@betteroffice/fonts` | 0.4.2 | 2026-10-27T11:27:19.778Z |
| `@usejunior/docx-core` | 0.25.0 | 2026-10-09T03:48:49.592Z |
| `@ironcalc/wasm` | 0.9.1 | 2026-10-21T13:47:07.423Z |

The first lockfile had 129 entries including the private root: 128 dependency
entries representing 125 distinct versions. Its complete preflight found six
remaining cooldown failures after the initial `@hono/node-server` override:
`encodeurl`, `express-rate-limit`, `hono`, `ip-address`, `jose` and `qs`.
Every signature passed under the publication-time expiry rule. The final lockfile
has 125 entries including the root, with 124 registry packages and no nested copies.
Every one is pinned and checked, including binaries for platforms we do not ship.
Offline signature fixtures are in [testdata/signatures.json](testdata/signatures.json).

## What the bundle leaves out

`@betteroffice/agents` declares `@modelcontextprotocol/sdk`, but only its `./mcp`
entry and its CLI import it, and omni's `engine.mjs` imports neither: it uses the
main entry and `@betteroffice/agents/render`. The SDK and the 88 packages only it
needs (express, hono, jose, ajv, qs and the rest) would sit in the bundle unloaded.
`npm.prune` in [pins.json](pins.json) names the SDK, and the builder leaves it out
of the extracted bundle, its manifest and NOTICES, together with whatever the
lockfile shows only it needs. A package a kept package also needs stays.

Everything stays in the lockfile and pins, and is still downloaded, hashed and
signature-checked on every build. Only what is extracted changes. Opt-in is the
`prune` list: the browser driver has none, so it builds as before.

Two guards. `TestEngineScriptImportsOnlyWhatShips` (offline) fails if `engine.mjs`
imports a pruned package, a package that doesn't ship, or `@betteroffice/agents/mcp`.
During a build, with the packages extracted, the builder follows every string-literal
import from the names `engine.mjs` imports, across files and shipped packages, and
fails if any reaches a pruned package; the main entry and `./render` of `agents`
are checked that way. It reads source text, so it can't see a module name built at
run time or a file type it doesn't read; what it couldn't follow is printed. A new
`agents` release that makes its main entry import the SDK fails the build.
Declared edges alone can't show that, which is why the lockfile test names the one
allowed edge (`agents` to the SDK) and nothing else.

## Exact overrides

These change resolution within the dependents' own ranges, with one deliberate
exception, `content-type`; none bypasses cooldown or signature verification. Each is recorded with its reason in `npm.overrides`.

| Package | Version | Reason |
|---|---|---|
| `@hono/node-server` | 2.1.5 | Newest cooled release in `^1.19.9 || ^2.0.5` |
| `encodeurl` | 2.0.0 | Newest cooled release in every dependent's range |
| `express-rate-limit` | 8.7.1 | Newest cooled release in every dependent's range |
| `hono` | 4.13.14 | Newest cooled release in every dependent's range |
| `ip-address` | 10.7.5 | Newest cooled release in every dependent's range |
| `jose` | 6.2.13 | Newest cooled release in every dependent's range |
| `qs` | 6.17.0 | Newest cooled release in every dependent's range |
| `express` | 5.3.0 | Newest cooled release that fits one top-level `content-type` 2.x |
| `body-parser` | 2.4.0 | Patched release for CVE-2026-111181 and CVE-2026-12590 |
| `type-is` | 2.1.0 | Newest cooled release matching body-parser 2.4.0 |
| `content-type` | 2.1.0 | Required by body-parser 2.4.0 and express 5.3.0; outside the SDK's `^1.0.5` (see below) |
| `negotiator` | 1.0.0 | Newest compatible cooled release for that same flat tree |

The strict choice is to retain the ban on nested copies. body-parser 2.4.0, the
fix for two open advisories, and express 5.3.0 need `content-type` 2, while the SDK
(1.32.2) declares `^1.0.5`. Rather than nest a second copy, `content-type` is
overridden to 2.1.0 for the whole tree. This is the one override outside a
dependent's declared range. The SDK only calls `contentType.parse` (in
`server/sse.js` and `shared/mediaType.js`), which version 2 keeps. Revisit it when
the SDK moves to `content-type` 2.
The builder rejects unknown range syntax instead of guessing what it means.

## Building

```sh
make document-engine PINS=write
make document-engine
```

Both targets use the same Go builder as `make browser-driver`. It never runs npm,
so no install script can run. It:

1. Holds `package.json`, its exact overrides and the complete lockfile to the pins.
   Every package, optional or otherwise, must be top-level, exact, registry-resolved
   with a valid sha512, and free of install scripts, links and dev-only entries.
2. Checks each package's registry signature over `name@version:integrity` against
   the pinned key set. A key counts only if its expiry is unset or strictly later
   than the package's pinned publish time. An unknown key never counts. This allows
   historical npm packages signed before a retired key expired, as npm audit does.
3. Checks the registry publish time against the pin and applies the full seven-day
   cooldown to every package and Node. The existing `security_fix` advisory field
   remains the only way to waive cooldown; no pin here uses it.
4. Downloads every hashed tarball, including all optional binaries, and checks its
   actual `package.json` for identity, dependencies, licence and install scripts.
   Only `preinstall`, `install` and `postinstall` are install scripts; ordinary
   upstream build/test scripts are not executed.
5. Extracts Node's executable and licence, the engines and dependencies, and only
   the matching canvas binary. Linux uses the GNU binaries matching the pinned
   Node distribution; musl, Windows, Android and other architectures are excluded.
6. Writes `NOTICES`, listing every package's licence, including the fonts'
   Apache-2.0 and OFL-1.1 terms. Original licence and copyright files stay in each
   package; Node's complete licence stays at `LICENSE.node`.
7. Writes a manifest of every file's SHA-256, size and executable bit, then packs
   a deterministic tar.gz. Without `PINS=write`, any archive or manifest drift fails.

Output goes to ignored `dist/document-engine/`: four archives, unpacked directories
and a hash-checked download cache. No `node_modules`, cache or archive is tracked.
The second build with the same pins must change no source or artifact bytes.

## Where it goes

An installed bundle lives at
`~/.omni/servers/document-engine/<first 16 of the manifest hash>/`, beside other
pins rather than overwriting them. It is outside session sandboxes.

The base install does not carry the engines. First-use distribution supplies a
reader to `Bundle.Install`, which unpacks to staging, verifies every byte against
the compiled manifest pin and only then installs it. No runtime path invokes npm.
As with the browser bundle, publishing the archives and wiring their download URL
remain release/distribution work; no publication URL is invented here.

The document worker (`internal/docs`) stages the bundle once per client with
`Bundle.Stage`, into omni's home, and runs its Node only inside the sandbox, with
that directory to read and run and nothing to write.

The daemon's launch path selects the document bundle for a definition naming it.
`Bundle.Stage` copies it into the launch's private directory while checking every
byte against that manifest. Changed, missing or added files, a wrong manifest or a
wrong platform refuse the launch and remove the staged copy. The launch uses only
that checked copy. No document definition exists yet, so nothing runs the engines.

## Changing a pin

1. Select the newest stable release at least seven days old. Record the registry's
   exact publish time. Keep the Node pin identical to the browser driver's.
2. Change `package.json`, then run
   `npm install --package-lock-only --ignore-scripts` in this directory. Never edit
   the lockfile by hand. Check all transitive and optional packages together.
3. For a too-young transitive release, choose the newest cooled version satisfying
   every dependent range, add an exact npm override and record its reason in pins.
   Stop if none exists, or if any package has no valid signature under the key set.
4. Record every locked package's version, time and licence, all platform selections,
   and the registry signatures used by the offline regression test. Key rotations
   require a reviewed update from npm's keys endpoint, preserving the expiries.
5. Run the two builds above, then the Go checks and `make check`. Review pins,
   package files, fixtures and notices together. Publish archives as release work.

A security fix uses the browser README's advisory-based cooldown exception; all
other checks still apply. Provenance attestations are not checked. A process of the
same user outside a sandbox remains the runtime trust limit, as for the browser.

## Bundle sizes

Both bundles deliberately carry Node so either one can be fetched independently.
Sizes below are MiB (1,048,576 bytes); exact byte counts and hashes are in each
bundle's pins. The browser archives still match their original pins byte for byte.

| Platform | Browser compressed | Browser unpacked | Documents compressed | Documents unpacked | Sharing Node: compressed saving | Sharing Node: unpacked saving |
|---|---:|---:|---:|---:|---:|---:|

| darwin-amd64 | 40.4 | 123.4 | 80.8 | 228.8 | 37.4 | 110.3 |
| darwin-arm64 | 39.5 | 121.0 | 78.9 | 221.4 | 36.4 | 107.9 |
| linux-amd64 | 46.1 | 132.4 | 87.0 | 239.5 | 43.0 | 119.3 |
| linux-arm64 | 46.2 | 129.9 | 85.9 | 231.6 | 43.1 | 116.8 |

Compressed savings were measured by repacking the document archive with the same
Go tar/gzip settings after omitting `bin/node`, `LICENSE.node` and their manifest
records. Unpacked savings count the duplicate executable and licence bytes. These
are the payload savings before any new shared-runtime metadata; no Node-sharing
mechanism is introduced here.
