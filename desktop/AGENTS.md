# desktop: the omni app

The macOS app for omni: Electron, React and TypeScript, in `desktop/` of the omni
repository. The daemon owns sessions, tools, approvals, policy, cost and
history; this app shows them and asks the person. It holds no product logic the
daemon should own.

This file holds the rules for `desktop/`, on top of the repository's own
`AGENTS.md`, which an agent reads first. Agents that look for `CLAUDE.md` should
read both.

## Before editing

- Read `docs/design.md` for the UI design, `docs/desktop-pieces.md` for the
  smaller finished pieces, and `docs/ci-and-builds.md` for the contract and
  the size budget. The README covers packaging, signing, releases, updates
  and the daemon's restart rules.
- If the checkout has the maintainers' local notes, read their state page.
- Do not revert or overwrite unrelated changes.

## The daemon and the client in the same tree

The app is built on omni's TypeScript client, read from `../clients/ts`
(`file:` dependency, not on npm). The contract, packaging and live scripts build
the daemon from the repository root, so the app and its daemon always come from
one commit.

- Build the client before anything here: `(cd ../clients/ts && npm run -s build)`.
  Its `dist/` goes stale when the protocol moves, and the app then fails to
  typecheck for reasons that are not in `desktop/`.
- A change to the daemon's protocol and the app change that uses it land in the
  same commit. `make desktop-check` at the root builds the client and runs
  `npm run ci` here; `make gate` runs it when `desktop/` or `clients/ts` changed.

## Layout

| Path | Holds |
|---|---|
| `src/main` | The Electron main process. It holds the daemon's socket |
| `src/preload` | The bridge to the renderer: its whole reach. Keep it narrow |
| `src/renderer` | The React UI |
| `src/fixtures` | Every session and connection state, for the gallery and tests |
| `scripts/` | Contract, packaging, release checks, live drives of the built app |
| `packaging/` | Size and memory budget, entitlements, icons |

## Checking

```sh
npm run check        # typecheck, unit tests (vitest), build
npm run contract     # the typed client against this tree's daemon, fake model, scratch home
npm run contract:approvals
npm run ci           # check + contract: what CI runs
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
- **One press for a browser step, from the signed app only.** For a step in
  omni's browser the daemon takes that press itself as the yes, with no dialog,
  when the main process confirms it (`pressed`, with an `approval.challenge` its
  own connection got just before) and the daemon finds, by the code signature of
  the process at the other end of the socket, that it is this bundle signed with
  omni's Developer ID, launched plainly, with no debugger and none of the
  entitlements in `scripts/lib/entitlements.mjs`, and holding a window
  connection. The main process counts a press only for an approval the window
  was sent before it, and binds it, as the system delivers it, to the Allow
  button the page said the pointer was over (a click) or had the focus (a key):
  the press is the yes to that approval and that answer only, named in the
  challenge, and any other press gets the dialog. The daemon also needs the
  installed bundle, and every folder above it, to be ones the person can't
  change, and paces these yeses as it paces its dialog. Keep the fuses in `electron-builder.config.cjs` that stop
  another program running code as the app (RunAsNode, NODE_OPTIONS, the
  inspector switches) off, and add none of those entitlements: either would let
  a program stand in for the press. The page never asks for a challenge
  (`personFrame`). Unsigned and development builds get the dialog.
- **Never touch the real `~/.omni`.** Tests, contracts, `verify:install` and
  `measure` run on a scratch `OMNI_HOME` with a model on loopback. No real
  provider keys, and never run a login that could replace the person's own
  Claude Code or Codex sign-in.
- **The app makes no network calls of its own** except the signed updater.
  Model requests, tools and the browser belong to the daemon. The app bundle
  also carries `Contents/MacOS/omni Browser`, a copy of the Electron stub that
  runs only `src/main/browserHost.ts`: the daemon's browser driver starts it
  over a pipe, in a profile the daemon chose and wipes, and every request it
  makes goes through the daemon's egress proxy. It is the daemon's browser, not
  the app's: the app's main process never starts it, talks to it or loads a
  page.
- **Web pages run only in `omni Browser`.** Never load a web page in the app's
  main process or its window, and never give `omni Browser` a preload, IPC,
  node, a daemon client or the app's signing identifier: a page that breaks its
  renderer must find nothing there that reaches the socket or an approval.
  `entry.ts` picks the host by executable name, and the app's own binary
  refuses the host switch. `release-verify` checks that its identifier and
  cdhash differ from the app's, so the daemon's signed-app check never takes it
  for the app.
- **The daemon is never forced.** Only an older daemon is restarted, only once
  nothing is working, and one started outside the app only after asking. See
  the README's "The daemon".
- Every npm dependency is a dev dependency: Vite bundles everything and the app
  ships no `node_modules`. `npm run notices:check` keeps the third-party notices
  current.

## Notes

Design notes and review write-ups that are not part of the shipped docs stay in
the maintainers' local, untracked notes, never in a commit.

## Commits and pushing

- The repository's rules apply: commit only when asked, straight to `main`,
  push only when the owner says so, and never force-push.
- Subject: `desktop: <what is now true>` (or `contract:` for the contract
  scripts), lower case, in plain words, such as
  `desktop: a click arms one yes, not two`. The body explains why.
- The app is released from `desktop-v*` tags, the command line from `v*` tags.
  The README's "Releasing" says how.
