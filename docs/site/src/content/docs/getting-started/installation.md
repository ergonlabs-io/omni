---
title: Installation
summary: Install omni with the install script or from source, and understand
  what it creates under ~/.omni.
last_updated: 2026-12-06
related:
  - ../getting-started/introduction/
  - ../configuration/configuration-file/
  - ../reference/cli/
---

# Installation

omni is a single static binary. macOS and Linux, amd64 and arm64; there is no
Windows build, because the PTY launcher targets unix-like systems.

## Install script

```sh
curl -fsSL https://raw.githubusercontent.com/ergonlabs-io/omni/main/install.sh | sh
```

The script detects your platform, downloads the matching release archive,
verifies it against the release `checksums.txt`, installs the binary to
`~/.local/bin`, and runs `omni init` to create the `~/.omni` tree. A checksum
mismatch aborts the install; nothing is written.

It is idempotent — re-running it [upgrades in place](#upgrade), and `omni init`
never overwrites a config file you have edited.

### Options

| Flag | Environment | Meaning |
|---|---|---|
| `--version <tag>` | `OMNI_VERSION` | Install a specific release instead of the latest. The leading `v` is optional. |
| `--dir <path>` | `OMNI_INSTALL_DIR` | Where the binary goes. Default `~/.local/bin`. |
| `--no-init` | `OMNI_NO_INIT=1` | Install the binary only; run `omni init` yourself later. |
| | `OMNI_HOME` | Root of the config tree. Default `~/.omni`; honored by `omni init`. |
| | `GITHUB_TOKEN` | Authenticates the release lookup — for private repositories and API rate limits. |
| | `OMNI_SKIP_CHECKSUM=1` | Install without verifying. Not recommended. |

```sh
sh install.sh --dir /usr/local/bin     # system-wide
sh install.sh --version v0.3.0         # pin a release
sh install.sh --no-init                # binary only
```

If the install directory is not on your `PATH`, the script says so and prints
the line to add for your shell.

## From source

Go 1.26 or newer.

```sh
git clone https://github.com/ergonlabs-io/omni
cd omni
make build           # -> bin/omni
make install         # -> $PREFIX/bin/omni, PREFIX defaults to /usr/local
```

`make dist` cross-compiles the release archives and writes the same
`checksums.txt` the install script verifies against — the artifact names in
`make dist` and the ones in `install.sh` are one contract and change
together.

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
- The `omni` binary, by default `~/.local/bin/omni`.

Run it last: any later omni command that talks to the daemon starts one again.

## What gets created

`omni init` creates the configuration tree, and is safe to re-run:

```
~/.omni/                   0700
├── omni.conf              everything: defaults, backends, per-agent
├── credentials            0600; empty until you add a backend key
└── sessions/              0700; recorded sessions, files inside 0600
```

That is the whole tree. omni does not scaffold directories for features it
does not have yet — `ca/`, for the Tier 2 certificate authority, appears
when a CA is first generated.

`credentials` holds backend API keys and must stay mode `0600`. On a machine with
no `~/.omni`, `omni <agent>` does what `omni init` does before it starts — see
[API keys and credentials](../../configuration/credentials/).

Recorded sessions can contain source code and credentials, so `~/.omni` and
`sessions/` are created `0700`, explicitly rather than left to your umask.

`omni init` will **not** change the permissions of a directory that already
existed — if you created `~/.omni` yourself, or pointed `OMNI_HOME` at an
existing directory, it stays as you made it. Both `omni init` and
`omni config check` warn when that leaves it readable by others:

```
omni: warning: /home/you/.omni is 0755, not 0700 — recorded sessions,
  and everything else omni keeps, live here.
  fix with: chmod 0700 /home/you/.omni
```

This matters most with `OMNI_HOME` under a shared directory such as `/tmp`.

## Verify

```sh
omni --version
omni config path      # where omni thinks its home is
omni --help           # includes which agents were detected on PATH
```

`omni --help` reports each known agent as detected (with its resolved path)
or not found, which answers "is my agent installed" without a second command.

:::note[`omni init` never overrides your agent's behavior]
`omni init` writes a single `omni.conf`, and every key in it that would
change how an agent runs is commented out — a fresh install changes nothing
beyond recording. It also never rewrites a file that already exists, so
anything you put there is yours to maintain. Run `omni --dry-run claude` to
see the effective config and the line each value came from.
:::

Next: run your first session in the [Quickstart](../quickstart/).
