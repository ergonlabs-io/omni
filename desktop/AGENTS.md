# omni-desktop

The macOS app for [omni](https://github.com/ergonlabs-io/omni): Electron, React
and TypeScript. The daemon owns sessions, tools, approvals, policy, cost and
history; this app shows them and asks the person. It holds no product logic the
daemon should own.

This file is the agent-instruction file for the repository. Agents that look for
`CLAUDE.md` should read this one.

## Before editing

- Read `docs/design.md` for the UI design, `docs/desktop-pieces.md` for the
  smaller finished pieces, and `docs/ci-and-builds.md` for the contract, the pin
  and the size budget. The README covers packaging, signing, releases, updates
  and the daemon's restart rules.
- If the omni checkout beside this one has the maintainers' local notes, read
  their state page: it says what is pushed in both repos and which omni commit
  the app is pinned to.
- Do not revert or overwrite unrelated changes.

## The omni checkout beside this one

The app is built on omni's TypeScript client, read from `../omni/clients/ts`
(`file:` dependency, not on npm). The omni commit it is built and tested against
is `packaging/omni.pin`.

- Build the client before anything here: `(cd ../omni/clients/ts && npm run -s build)`.
  Its `dist/` goes stale when omni moves, and the app then fails to typecheck
  for reasons that are not in this repo.
- A change that needs a daemon change lands in omni first (gated and pushed
  there), then the pin moves here in its own commit. `npm run pin-age` fails a
  pin older than 21 days.
- `OMNI_SRC` points the contract and packaging scripts at another omni checkout.

## Layout

| Path | Holds |
|---|---|
| `src/main` | The Electron main process. It holds the daemon's socket |
| `src/preload` | The bridge to the renderer: its whole reach. Keep it narrow |
| `src/renderer` | The React UI |
| `src/fixtures` | Every session and connection state, for the gallery and tests |
| `scripts/` | Contract, packaging, release checks, live drives of the built app |
| `packaging/` | The omni pin, size and memory budget, entitlements, icons |

## Checking

```sh
npm run check        # typecheck, unit tests (vitest), build
npm run contract     # the typed client against the pinned daemon, fake model, scratch home
npm run contract:approvals
npm run ci           # check + pin-age + contract: what CI runs
npm run web          # the UI alone in a browser on fixtures, at http://127.0.0.1:5199
```

- Run `npm run ci` before pushing anything that touches the client, the main
  process or approvals.
- **Add a fixture whenever you add a state.** The ⌘K state gallery and
  `node scripts/shots.mjs <dir>` (with `npm run web` running) show every one;
  look at a UI change in both themes (`--theme=light`).
- The live scripts (`scripts/live-*.mjs`, `check-pieces.mjs`) drive the built
  app in real Electron against a real daemon on a scratch home with a fake model.
  Use them for anything a unit test can't see.
- A change that grows the app raises `packaging/budget.json` in the same commit
  and says why.

## Rules that are easy to break

- **The person's yes is the daemon's, not the app's.** An approval for a tainted
  session is confirmed in omni's own system dialog (`approval.confirm`), asked
  only just after a real click or key press in the window, one press for one
  yes. Nothing in the renderer or preload may answer an approval, hold a token
  that does, or turn one press into several asks.
- **Never touch the real `~/.omni`.** Tests, contracts, `verify:install` and
  `measure` run on a scratch `OMNI_HOME` with a model on loopback. No real
  provider keys, and never run a login that could replace the person's own
  Claude Code or Codex sign-in.
- **The app makes no network calls of its own** except the signed updater.
  Model requests, tools and the browser belong to the daemon.
- **The daemon is never forced.** Only an older daemon is restarted, only once
  nothing is working, and one started outside the app only after asking. See
  the README's "The daemon".
- Every npm dependency is a dev dependency: Vite bundles everything and the app
  ships no `node_modules`. `npm run notices:check` keeps the third-party notices
  current.

## Notes

Design notes and review write-ups that are not part of the shipped docs stay in
the maintainers' local, untracked notes beside the omni checkout, never in a
commit here.

## Commits and pushing

- Commit only when asked. Work goes straight to `main`; push only when the owner
  says so, and never force-push.
- Subject: `desktop: <what is now true>` (or `contract:` for the contract
  scripts), lower case, in plain words, such as
  `desktop: a click arms one yes, not two`. A pin move says what the new omni
  brings. The body explains why.
