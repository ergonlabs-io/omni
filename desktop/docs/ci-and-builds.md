# CI and the builds

## What runs where

| Workflow | When | What it does | Secrets |
|---|---|---|---|
| `ci.yml` / `check` | every pull request, every push to main | checks out omni at the commit in `packaging/omni.pin`, then `npm run ci`: typecheck, unit tests, build, and the **contract** against the real daemon | none (`OMNI_CHECKOUT_TOKEN` only if omni is private) |
| `ci.yml` / `budget` | same | packages **both** architectures (ad hoc signed) and runs `npm run size-gate` | none |
| `release.yml` | a `v*` tag; a manual run only verifies | the same build, signed and notarized, then verifies, gates size and memory; a second job, the only one that can write, publishes the files with their `SHA256SUMS` | the signing secrets (see the README) |

Nothing in `ci.yml` signs, notarizes or publishes.

## The contract

`npm run contract` (`scripts/contract.mjs`) builds the daemon from the omni checkout (`OMNI_SRC`, default `../omni`; `OMNI_BIN` uses a binary you already have), starts it on a throwaway `OMNI_HOME` with a fake model on loopback, and runs:

1. the check that a fresh home says `no_model` and that a model set afterward is seen with no restart, and
2. `runContract` from `@ergonlabs/omni-client/contract`, the client package's own round trip, over the same socket transport the app uses.

It touches nothing of the real `~/.omni`, and no key is needed. In CI (`CI` is set) it fails if the checkout is not the pinned commit; on a laptop it warns, because being ahead of the pin on purpose is normal. `npm run ci` is `check`, then `pin-age`, then `contract`, which is what CI runs.

## The pin's age

`npm run pin-age` (`scripts/pin-age.mjs`) fails when the commit in `packaging/omni.pin` is more than 21 days old, by its commit date in the omni checkout (`OMNI_SRC`). A pin left behind means CI and releases build and test a daemon nobody runs any more. Where the checkout knows omni's `main`, it also says how many commits behind it the pin is; that is only said, because CI's checkout holds the pinned commit alone. `OMNI_PIN_MAX_DAYS` changes the limit, for a release branch that means to stay on an older daemon. To move the pin, set it to the omni commit, then run `npm run ci` against that checkout.

```bash
OMNI_SRC=/path/to/omni npm run ci
```

## The budget

`packaging/budget.json` holds four limits. Each failure names the limit and by how much it is over, for example `OVER download (dmg): 165 MB is 15 MB (10%) over the limit of 150 MB`.

| Limit | Gated in | How |
|---|---|---|
| `dmgMB`, `installMB` | `ci.yml`, `release.yml`, for **each** architecture | `npm run size-gate`: the dmg's size and `dist/mac*/omni.app` |
| `idleMB`, `daemonIdleMB` | `release.yml` (Apple silicon build) and locally | `npm run measure`: installs the dmg, opens the app against a fake model, makes five sessions, samples RSS |

**Idle memory is gated in the `budget` job**, after the size gate, with `npm run measure` on the Apple silicon build: five warm sessions, 15 seconds of settling, the middle of five samples, against `packaging/budget.json`. It has not run on a hosted runner yet, because nothing here can trigger one; if its numbers prove too noisy on a shared runner, make that step `continue-on-error` and keep it as a local check. `release.yml` runs the same measurement on what it ships. The **Intel app's memory is not measured anywhere in CI**: the runner is Apple silicon, and Rosetta numbers are not an Intel Mac's. Run `OMNI_ARCHS=x64 npm run package && npm run measure` on an Intel Mac before a release that changes memory behavior.

The limits apply to each architecture separately, with the same numbers, which is the stricter reading.

## Architectures

`OMNI_ARCHS` picks what `npm run package`, `release:verify` and `size-gate` build or check: `host` (default, this Mac's), `arm64`, `x64`, `all`, or a list.

- Each architecture gets its own app and its own daemon: `go build` with `GOARCH=arm64|amd64`, `CGO_ENABLED=0`, put in `dist/sidecar/<arch>/omni` and copied into the app as `bin/omni` (`${arch}` in `extraResources`).
- Output: `omni-<version>-arm64.dmg`/`.zip` and `omni-<version>-x64.dmg`/`.zip`, plus blockmaps, plus **one** `latest-mac.yml` naming both zips.
- The release runs on one Apple silicon runner that builds both. Two runners would each write a `latest-mac.yml`, and the one uploaded last would hide the other architecture from the updater.
- **The updater picks by name.** electron-updater reads `latest-mac.yml`; on an Apple silicon Mac (including under Rosetta) it takes the zip whose name contains `arm64`, and on an Intel Mac it drops those and takes the other. `release:verify` checks both zips are named for their architecture and listed with a hash. An Intel Mac that already installed the old arm64-only releases never could, so nothing changes for anyone who has an app.

### Separate builds, not universal

A universal app carries both Electron frameworks and both daemons in every download. Not measured here (the x64 Electron isn't in the offline cache), but the app is almost all Electron, so a universal build is roughly double: the arm64 numbers are 129 MB download and 286 MB installed (`docs/measurements.jsonl`), so about 240 to 260 MB and 500 to 570 MB, against limits of 150 and 350. Everyone would download and update twice what they use. Separate builds keep each at today's size, at the cost of two dmgs on the release page. Their names say which is which, and the updater chooses on its own.

### What is not verified

- The Intel build has not been built here: the x64 Electron zip is not in the offline cache and nothing here may use the network. It is untested until `ci.yml`'s `budget` job or `release.yml` runs it. The first run could find a sizing problem (the x64 app's size vs the budget) or a cross-build problem.
- On a Mac without Rosetta, `package` builds the Intel daemon but cannot run it; it checks it is x86-64 and trusts the version flags (the same `make` line as arm64), and `release:verify` runs it under `arch -x86_64` when it can.
- `electronDist` (this Mac's own Electron, no download) is used only for a host-only build; any build that includes the other architecture downloads Electron for it.
- The workflows were not run, and `actionlint` is not installed on this machine, so they were checked only as YAML.
