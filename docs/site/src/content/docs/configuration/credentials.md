---
title: API keys and credentials
summary: Why keys never go in omni.conf, the ~/.omni/credentials file, its
  0600 requirement, and how it differs from exporting a variable.
last_updated: 2026-09-02
related:
  - ../configuration/configuration-file/
  - ../interception/model-routing/
  - ../reference/config-schema/
---

# API keys and credentials

Routing sends your requests to a backend that is not your agent's provider,
so omni has to authenticate to that backend itself. It needs a key — and
there is exactly one place you may put one, which is not `omni.conf`.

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

## Two places a key can come from

omni looks up `api_key_env` in two places, in this order:

1. **Its own environment** — whatever you exported in the shell that ran
   `omni`.
2. **`~/.omni/credentials`** — an optional file of `NAME=value` lines.

The environment wins, which makes exporting the variable the natural way to
override the stored key for one run:

```sh
OPENROUTER_API_KEY=sk-or-v1-other omni claude    # just this once
```

Native sessions don't get either. See
[Native sessions](../configuration-file/#native-sessions).

## A command that prints a key

A gateway with short-lived keys can have a command print one, instead of
`api_key_env`:

```toml
[backends.gateway]
base_url       = "https://gateway.example.com"
api_key_helper = ["/usr/local/bin/gateway-key", "--profile", "work"]
```

This is for native sessions, so it's refused with every other real key for now:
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
