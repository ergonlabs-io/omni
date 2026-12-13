---
title: Installation
summary: Install the desktop app on a Mac, or the command line with the install
  script or from source, and what it creates under ~/.omni.
last_updated: 2026-12-11
related:
  - ../getting-started/introduction/
  - ../configuration/configuration-file/
  - ../reference/cli/
---

# Installation

## On a Mac: the desktop app

Most people should start here. The [desktop app](../../sessions/desktop-app/) runs on
Apple silicon and Intel Macs, carries everything it needs, and doesn't need the command
line. Download the `.dmg` from
the newest **omni app** release on
[omni's releases page](https://github.com/ergonlabs-io/omni/releases) and
drag omni to **Applications**. The app isn't signed by Apple yet, so the first time you
open it you allow it in **System Settings > Privacy & Security** with **Open Anyway**:
[The desktop app](../../sessions/desktop-app/#install) has each step. Then try
[Your first task](../first-task/).

Install the command line as well if you want it: a few answers, such as a yes to a task
that has read something from outside, are given in Terminal. The app and the command line
share one daemon and one `~/.omni`.

## The command line

omni is a single static binary for macOS and Linux, amd64 and arm64. There is no
Windows build. On Linux, the command line is how you use omni.

On Linux, [native sessions](../../sessions/native-sessions/) need
[bubblewrap](https://github.com/containers/bubblewrap) (`bwrap`) from your distribution.
Documents and the browser need a download that `omni setup` makes after asking.

### Install script

```sh
curl -fsSL https://raw.githubusercontent.com/ergonlabs-io/omni/main/install.sh | sh
```

The script detects your platform, downloads the matching release archive,
verifies it against the release `checksums.txt`, installs the binary to
`~/.local/bin`, and runs `omni init` to create the `~/.omni` tree. A checksum
mismatch aborts the install; nothing is written. The checksum shows that the
download is the file the release lists, not who made it: it is not a signature.

It is safe to run again: it replaces the binary (see [Upgrade](#upgrade)), and
`omni init` never overwrites a config file you have edited.

#### Options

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
sh install.sh --version v1.0.0         # pin a release
sh install.sh --no-init                # binary only
```

`/usr/local/bin` is usually not writable by you, so the script refuses it unless you
run it with `sudo` and `--dir` (`curl -fsSL … | sudo sh -s -- --dir /usr/local/bin`).
Under `sudo` it installs the binary only, and leaves `~/.omni` for you to create:
run `omni init` as yourself afterwards. Without `sudo`, keep the default directory.

If the install directory is not on your `PATH`, the script says so and prints
the line to add for your shell.

### From source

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

### Upgrade

Run the install script again. A daemon that is running keeps the old version until it can
be restarted without cutting anything off: see
[Upgrade and uninstall](../upgrade-uninstall/).

### Uninstall

```sh
omni daemon uninstall
```

It stops the daemon and lists what is left for you to delete: see
[Uninstall](../upgrade-uninstall/#uninstall).

### What gets created

`omni init` creates the configuration tree, and is safe to re-run:

```
~/.omni/                   0700
├── omni.conf              everything: defaults, backends, per-agent
├── credentials            0600; empty until you add a backend key
└── sessions/              0700; recorded sessions, files inside 0600
```

That is all `init` creates. The daemon and the features you use add more as they go.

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

### Verify

```sh
omni --version
omni config path      # where omni thinks its home is
omni --help           # includes which agents were detected on PATH
```

`omni --help` reports each known agent as detected (with its resolved path)
or not found, which answers "is my agent installed" without a second command.

:::note[`omni init` never overrides your agent's behavior]
`omni init` writes a single `omni.conf`, and every key in it that would
change how an agent runs is commented out — a fresh install records nothing. It also never rewrites a file that already exists, so
anything you put there is yours to maintain. Run `omni --dry-run claude` to
see the effective config and the line each value came from.
:::

Next: run your first session in the [Quickstart](../quickstart/).
