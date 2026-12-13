---
title: Upgrade and uninstall
summary: What happens to a running daemon when you upgrade, and how to remove
  omni.
last_updated: 2026-12-10
related:
  - ../installation/
  - ../../sessions/desktop-app/
---

# Upgrade and uninstall

## Upgrade

Run the install script again, or `git pull && make install` for a build from
source. A daemon that was running goes on running the old version until it is
restarted. The newer omni does that itself, at `omni init` (which the install
script ends with) or at the next command that talks to the daemon, when it cuts
nothing off. It leaves the daemon, and says why, while:

- a native session is in the middle of a turn,
- a session is waiting for your answer,
- a background task is unfinished, or
- a schedule is active, because a restart holds every schedule until you resume it.

Restart it when that's done, or now with `--force`:

```sh
omni daemon restart
```

Agents running in a terminal carry on through a restart, and their sessions are
still there afterwards. A browser omni's daemon was running for them closes, and
settings given to the old daemon with `omni -c ... serve` are not carried over.

An omni older than the daemon never replaces it; it only says so. With two
copies on one machine, such as the CLI and the one the desktop app carries, the
daemon is whichever started it, until a newer CLI restarts it. Versions that
can't be put in order, such as a build from an untagged source tree, are never
restarted on their own.

## Uninstall

```sh
omni daemon uninstall
```

This stops the daemon, removes the launchd agent or systemd unit that
`omni serve --install` wrote, and lists what is left for you to delete:

- `~/.omni` (or `OMNI_HOME`): sessions, settings and downloaded bundles.
- Your keychain: API keys and MCP sign-ins you added, under `omni-provider-keys`,
  `omni-mcp-auth` and `omni-skill-identity`. Remove them first with
  `omni key remove <provider>` and `omni mcp logout <server>`.
- On macOS, the Keychain item `Chromium Safe Storage`: the key omni's Chrome for
  Testing kept browser cookies under. Other Chromium-based browsers use the same item,
  so delete it only if you run none of them
  (`security delete-generic-password -s 'Chromium Safe Storage'`).
- The `omni` binary, by default `~/.local/bin/omni`.

Run it last: any later omni command that talks to the daemon starts one again.

## The desktop app

Updates are manual for now: quit the app, download the new `.dmg` from
the newest **omni app** release on
[omni's releases page](https://github.com/ergonlabs-io/omni/releases), and drag
omni to **Applications**, replacing the old one. You only need to quit the app first: the
daemon keeps your sessions, and the new app restarts its older daemon once nothing is
working, asking first if the command line started it. A signed build that updates itself
is coming. See [Install](../../sessions/desktop-app/#install) for the one-time
**Open Anyway** step.

Moving omni to the Trash doesn't stop its daemon. To remove it, quit the app, run
`omni daemon stop` (or end the `omni serve` process in Activity Monitor), move omni to the
Trash, and delete `~/.omni` and the keychain items above if you want them gone.
