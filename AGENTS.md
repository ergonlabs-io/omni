# omni

An AI assistant that works on a person's own files and asks before anything
risky. One Go binary: a local daemon (`omni serve`), a command line, a proxy for
wrapped Claude Code and Codex sessions, and omni's own native agent loop. The
macOS app is in `desktop/` (Electron), built on `clients/ts` and on a daemon
built from the same commit.

This file is the agent-instruction file for the repository. Agents that look for
`CLAUDE.md` should read this one.

## Before editing

- If your checkout has the maintainers' local notes (untracked, outside this
  repository's history), read their state page and task board first.
- Public docs are in `docs/site/` (Astro; see `docs/site/AGENTS.md`).
- Work in `desktop/` follows `desktop/AGENTS.md` as well as this file.
- Start from the smallest relevant package, nearby test or call site.
- Do not revert or overwrite unrelated changes. Other sessions may be working
  in worktrees beside this checkout.

## Layout

| Path | Holds |
|---|---|
| `cmd/omni` | The CLI and `omni serve` |
| `cmd/omni-relay` | The self-hostable relay (ships experimental at 1.0) |
| `cmd/omni-bench` | The benchmark harness |
| `internal/` | Everything else, one concern per package |
| `clients/ts` | The TypeScript client the desktop app uses |
| `desktop` | The macOS app: Electron, React and TypeScript (`desktop/AGENTS.md`) |
| `docs/site` | The user documentation site |
| `scripts/` | The gate, notices, release checks |

Packages are layered (core, protocol, services, agents, runtime, commands), and
`layers_test.go` enforces it: a package may import its own layer or a lower one.
A new package fails that test until it is given a layer there.

## Building and checking

```sh
make build        # bin/omni
make check        # fmt-check, vet, test-sleep check, tests, search tests (+ sandbox tests on macOS)
make test-changed # what the branch changed and all that depends on it, under race
make desktop-check # the app's checks in desktop/: typecheck, tests, build, contract
make test-race
make smoke
make gate         # the full gate a change passes before it merges (scripts/gate.sh)
```

- **`make test-changed` before handing off.** It tests what the branch changed
  against `origin/main` and every package that depends on it, under race, and
  says why each package is in. The full `make gate` runs once per merge.
- **`make gate` before pushing any change to Go code.** Targeted tests are not
  enough: whole-module guards (layering, nothing assigns a `Gate`, stale
  generated client) only fail there. It takes 25 to 30 minutes. Use
  `GATE_SKIP=linux` when Docker is down, `GATE_OUT=dir` to keep logs (never under
  `/tmp`, which a reboot clears), and run it on AC power with the lid open: a
  sleeping Mac stops the test clocks.
- The client and bundle steps need Node of the major version pinned in
  `internal/mcp/firstparty/driver/pins.json`, first on PATH or as `NODE=path`.
  After a re-pin, `make browser-driver` / `make document-engine` rebuild `dist/`.
- A test that fails once under load: rerun it alone before calling it real.
- Keep stress and load tests at levels a real laptop sees. Don't peg the
  machine.
- `TestPackagesFollowTheLayers` fails in a checkout that has stray untracked
  `.go` files anywhere in the tree; a clean worktree doesn't.

## Rules that are easy to break

- **The protocol and the TS client move together.** A change to a method or
  schema the daemon exposes needs `cd clients/ts && npm run gen`, committed with
  it; `npm run check` there fails on a stale `generated.ts`. The app change that
  goes with it lands in the same commit: `make desktop-check` runs the app's
  checks, and `make gate` runs them when `desktop/` or `clients/ts` changed.
- **No `time.Sleep` in a test** unless a `// sleep: reason` comment says why
  (`scripts/checksleeps`).
- **stdout is for output only.** `omni` with no arguments writes nothing to
  stdout (`make smoke` checks it). Diagnostics go to stderr.
- **Credentials never reach disk.** Recordings redact credential headers.
  Recorded sessions are gitignored anywhere in the tree. Fixtures live under
  `testdata/` folders, and `corpus_test.go` refuses what a browser showed a
  session: browsing fixtures come from hand-written mock sites.
- **The taint gate and approvals are the product.** Never add a path that opens
  the gate, answers an approval, or lets a program stand in for the person's
  yes. Anything shown to a person in an approval is quoted, never cleaned.
- **Tests use fakes, not real accounts.** No real provider keys in tests or
  reviews: use the replay or loopback backends. Never run a login that could
  replace the person's own Claude Code or Codex sign-in (a throwaway `HOME` is
  not enough; credentials live in the Keychain).
- When omni's routing misbehaves, record a session (`omni --record ...`) and
  read `~/.omni/sessions/<ts>/exchanges.jsonl` before forming a theory.

## Notes and private docs

Design notes, surveys, eval data and spike write-ups stay in the maintainers'
local, untracked notes. Never commit a note with code, and check a branch's diff
adds none before merging. This repository is public: commit messages and code
comments never quote or cite private notes, task IDs or planning docs.

Before removing a worktree, run `git -C <wt> status --ignored --short` and keep
anything worth keeping (`bench-out/` holds benchmark data and is ignored).

## Comments

Comments say why, in place, in plain sentences. Cite durable things: sections
of this file, public docs, upstream docs. Never cite task IDs or planning docs;
git history records provenance.

## Commits and pushing

- Releases: `v*` tags release the command line (`.github/workflows/release.yml`),
  `desktop-v*` tags the app (`.github/workflows/desktop-release.yml`). The
  command line's release keeps GitHub's "latest", which `install.sh` reads.
- Commit only when asked. Work goes straight to `main`, with no pull requests:
  rebase on `origin/main`, gate, then fast-forward. Push only when the owner
  says so, and never force-push.
- Subject: `<area>: <what is now true>`, lower case, in plain words (for example
  `daemon: the dialog is measured before it is shown`). The body explains why,
  and what was considered and rejected.
