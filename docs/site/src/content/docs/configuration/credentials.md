---
title: API keys and credentials
summary: Adding your own API key for native sessions, where omni keeps it and how
  to remove it; why keys never go in omni.conf; the ~/.omni/credentials file for
  routing backends.
last_updated: 2026-11-06
related:
  - ../configuration/configuration-file/
  - ../interception/model-routing/
  - ../reference/config-schema/
---

# API keys and credentials

## Your own API key, for native sessions

omni's own sessions call Anthropic's or OpenAI's API with a key you add to omni. Make
an API key in the provider's console (a Claude or ChatGPT subscription sign-in isn't
taken), give it a spending limit there, and add it:

```sh
omni key add anthropic      # or: omni key add openai
```

omni asks for the key at the terminal and doesn't show what you type. It never takes
a key as an argument, which other programs on your machine can see, or from a pipe,
so it has to be run in a terminal. The desktop app adds a key from its settings
instead.

### Where it's kept

In your OS keychain, under **omni provider API keys**: the macOS login keychain, or on
Linux the Secret Service (GNOME Keyring, KWallet or similar) through `secret-tool`,
which you may need to install (`libsecret-tools` on Debian and Ubuntu, `libsecret` on
Fedora and Arch).

A Linux machine with no keyring (a server, a container, an SSH login with no Secret
Service) keeps the key in `~/.omni/provider-keys.secret` instead, and says so when you
add it and in `omni key list`. The file is mode `0600` and **not encrypted**: any program
running as you outside a session's sandbox can read it, and with
[`sandbox.external`](../configuration-file/) so can a session's commands, unless
whatever sandboxes them prevents it. omni won't use the file if others can read it. A
keyring that is locked or failing is an error, not a reason to write the file.

`~/.omni/provider-keys.json` records which providers have a key, when each was added
and which projects it covers. It holds no key.

The daemon reads the key when a native session needs it, and sends it to that
provider's API in a request header. It never goes in omni's log, `omni.conf`,
`omni config show`, a recording, a session's log, an error message, or the
environment of a command a session runs. A command's sandbox can't reach the keychain
or omni's home, and if the key turns up in a command's output anyway, as from a file
you left it in, it's taken out before the session keeps it. omni can't show it back
to you: `omni key` lists providers, not keys.

### Which projects it covers

A key covers the projects you enable it for, and no others. When you add one, omni
asks whether it's for the project of the folder you're in, the default, or for every
project:

```
Use it for [1] the project of /Users/you/src/shop (the default) or [2] every project?
```

A native session in a project the key doesn't cover is refused, and says how to
enable it. To change what it covers:

```sh
omni key enable anthropic                  # add this folder's project
omni key disable anthropic                 # take it away
omni key enable anthropic --all-projects   # every project, now and later
omni key disable anthropic --all-projects  # back to the projects you name
```

`omni key add anthropic --all-projects` skips the question. `omni key` lists each
provider and what its key covers.

### A spend cap

The first key you add shows what [`[budget]`](../configuration-file/#budgets-and-circuit-breakers)
allows, and offers a daily cap in dollars: once native and wrapped sessions on this
machine have spent that much in a day, at list price, the session that reaches it
stops, keeps its work, and says why, until the next day or until you clear it with
`omni breaker clear`. Set or change it any time:

```sh
omni key cap 10      # $10 a day
omni key cap none    # no cap
```

A cap in `omni.conf` wins over this one.

### Removing it

```sh
omni key remove anthropic
```

That takes the key out of where it was kept, and off the list. A session that's in the middle
of a turn finishes it; its next turn finds no key. Adding a key again replaces the
old one. You can also delete the item named **omni provider API keys** in Keychain
Access or Seahorse: a session that needs it then says to add it again.

### Keys omni doesn't use for this

A native session doesn't use `ANTHROPIC_API_KEY` or `OPENAI_API_KEY` from your
environment or the credentials file below, because a key there may be for something
else. Run `omni key add` with it instead. See
[Native sessions](../configuration-file/#native-sessions-run-on-a-key-you-add).

Routing sends your requests to a backend that is not your agent's provider,
so omni has to authenticate to that backend itself. It needs a key — and
there is exactly one place you may put one, which is not `omni.conf`.

## The browser's Keychain item (macOS)

For real websites, omni's browser on macOS is its own Chrome for Testing (`omni setup
chrome`), which keeps its cookies under the login Keychain item **Chromium Safe
Storage**, account **Chromium**. It isn't your Chrome's **Chrome Safe Storage**, which
omni never uses. To remove it, clear every project's browser first, then delete the
item in Keychain Access: a profile it keyed can't be read without it. A Chromium you
run yourself uses an item of the same name, so omni won't start its browser if it
finds one it didn't make.

## Keys never go in config

A backend names the *variable* holding its key, never the key:

```toml
[backends.openrouter]
base_url    = "https://openrouter.ai/api"
api_key_env = "OPENROUTER_API_KEY"   # a name, not a secret
```

Pasting the key itself anywhere in a config file is refused at load, not
warned about:

```
omni: config: refusing to load: backends.openrouter.api_key_env: value looks
  like a credential (API key or bearer token) — never put credentials in
  config; they come from the environment or the agent's own auth
  (~/.omni/omni.conf:47)
```

`omni.conf` is created world-readable, gets committed to dotfile repos, and
is the first thing people paste into a bug report. It is the wrong container
for a secret, and a rule that only warned would be a rule everyone ignored.

## Keys for routing backends

The rest of this page is about routing: a key omni uses to reach a backend other than
your agent's provider.

### Two places a key can come from

omni looks up `api_key_env` in two places, in this order:

1. **Its own environment** — whatever you exported in the shell that ran
   `omni`.
2. **`~/.omni/credentials`** — an optional file of `NAME=value` lines.

The environment wins, which makes exporting the variable the natural way to
override the stored key for one run:

```sh
OPENROUTER_API_KEY=sk-or-v1-other omni claude    # just this once
```

Native sessions don't use either: they run on [a key you add](#your-own-api-key-for-native-sessions).

## A command that prints a key

A gateway with short-lived keys can have a command print one, instead of
`api_key_env`:

```toml
[backends.gateway]
base_url       = "https://gateway.example.com"
api_key_helper = ["/usr/local/bin/gateway-key", "--profile", "work"]
```

This is for native sessions, so it's refused like a key from the environment unless
`native.allow_real_credentials` is on:
see [Native sessions](../configuration-file/#native-sessions). A routing rule can't
target such a backend.

It's a program's absolute path and its arguments, with no shell. It can only be set
in `~/.omni/omni.conf`: a repo's `.omni.conf`, `OMNI_*` variables, `omni -c` and
clients can't set it. `omni config show` names the program and counts the arguments.

**Where it runs.** The daemon runs it, as the user running the daemon, outside any
sandbox, in `/`, with the daemon's environment and nothing on standard input. A
session never starts it, and never sees it or what it prints. Keep the program
somewhere no session can write, because it runs with none of a session's limits.
omni won't run a program that isn't a file, or that its group or anyone else can
write.

**What it has to do.** Print one key, with no spaces, and exit 0, within 30 seconds
and 64 KiB. Anything else gets no key, and the session says how it failed, such as
`exit status 1`. Standard error isn't read, and nothing the command prints is logged,
recorded or written to disk.

**When it runs.** When a request needs a key, and no more than one at a time for a
backend. A key is used for 5 minutes. After that requests carry on with it while a
new one is fetched behind them, so a slow helper holds up nobody. A 401 drops the
key, and the call goes again with a new one, if the command prints a different one.
Requests only wait when there is no key at all, and a failure stands for 10 seconds
rather than being run again for each request.

### Claude on Vertex AI

For a backend with `api_style = "anthropic-vertex"`, the helper prints a Google OAuth
access token. omni holds no Google credential of its own: it never signs in, reads
`~/.config/gcloud` or an application default credentials file, or asks the metadata
server. Sign in with `gcloud` yourself, outside omni, and let the helper ask it for a
token:

```toml
[backends.gcp]
api_style      = "anthropic-vertex"
vertex_project = "my-project-123"
api_key_helper = ["/opt/homebrew/bin/gcloud", "auth", "print-access-token"]
```

Use `command -v gcloud` for the absolute path, since the daemon's `PATH` isn't your
shell's. To call Vertex as a service account without a key file, impersonate it: your
own account needs the Service Account Token Creator role on that account, and the
account needs a role that can call the model, such as Vertex AI User.

```toml
api_key_helper = ["/opt/homebrew/bin/gcloud", "auth", "print-access-token",
                  "--impersonate-service-account=omni@my-project-123.iam.gserviceaccount.com"]
```

A token lasts about an hour, and omni asks for a new one every 5 minutes of use. `gcloud`
takes a few seconds to start, which the helper's 30 seconds allow for. If the helper
fails with `exit status 1`, run the same command in a terminal: it is usually a sign-in
that has expired (`gcloud auth login`).

## The credentials file

Create it yourself — `omni init` does not, because an empty secrets file
teaches nothing:

```sh
printf 'OPENROUTER_API_KEY=sk-or-v1-...\n' > ~/.omni/credentials
chmod 600 ~/.omni/credentials
```

The format is deliberately boring. One `NAME=value` per line, `#` comments,
blank lines ignored:

```sh
# ~/.omni/credentials
OPENROUTER_API_KEY=sk-or-v1-...
export TOGETHER_API_KEY="tok-..."      # a leading `export` is accepted
GROQ_API_KEY='gsk-...'                 # so is one pair of quotes
```

`NAME` must be a valid environment variable name, and matching some
backend's `api_key_env` is the only thing that makes it useful. Nothing is
expanded and no escape sequences are interpreted — `$OTHER` and `\n` are
literal characters in the value, because a key has to survive verbatim.

### It must be mode 0600

A credentials file that anyone else can read is refused, not read:

```
omni: config: refusing to load: credentials: credentials file is 0644, not
  0600 — it holds API keys and must not be readable by anyone else; fix
  with: chmod 0600 /Users/you/.omni/credentials
```

Reading it anyway would leave the key exposed while teaching you that the
mode does not matter. Stricter is fine: `0400` is accepted.

## What the file is not

It is not a config layer, and the distinction is load-bearing:

- It is **never merged into your configuration**. `omni config show` will not
  print it — the output stays safe to paste into an issue.
- It is **never recorded**, in a session or anywhere else.
- It is **never put into omni's environment**, which means it is never
  inherited by the agent omni launches.

That last point is the substantive difference between the two sources. omni
hands the child agent its own environment, so a key you `export` in your
shell is visible to the agent; a key kept in the credentials file is used by
omni alone, to authenticate to the backend, and the agent never sees it. If
you would rather your coding agent could not read your OpenRouter key, that
is the reason to use the file.

## Checking what resolved

`omni config check` reports a backend whose key resolves from neither place,
naming both:

```
warning: backends.openrouter.api_key_env: $OPENROUTER_API_KEY is set neither
  in the environment nor in /Users/you/.omni/credentials; routes to backend
  "openrouter" will fail (~/.omni/omni.conf:47)
```

It is a warning there because a backend can be declared and never targeted.
Once a routing rule actually points at it, the same problem stops a launch
outright rather than letting the agent start and fail on its first matching
request.

Neither command ever prints a key, and no error message quotes a value read
from the credentials file — only names, line numbers, and the path.
