---
title: Configuration file
summary: The ~/.omni tree, omni.conf's TOML keys, which settings win, and how to
  find out which layer set a value.
last_updated: 2026-12-07
related:
  - ../getting-started/installation/
  - ../reference/cli/
---

# Configuration

omni reads TOML. `omni init` writes a fully commented `~/.omni/omni.conf`,
which is the fastest way to see most keys with their defaults.

```sh
omni config path            # print the home directory
omni config show            # effective config, annotated with provenance
omni config check           # validate without launching anything
```

## Precedence

Lowest to highest. Later wins per key — a deep merge, not a whole-file
replace.

| | Layer | Scope |
|---|---|---|
| 1 | Built-in defaults | compiled in |
| 2 | `~/.omni/settings.d/` | what omni saves from the app, [`omni gateway`](../gateways/), `omni models set` and `omni key cap` |
| 3 | `~/.omni/omni.conf` `[defaults]` and other global tables | global |
| 4 | `~/.omni/omni.conf` `[agents.X]` | per-agent |
| 5 | `./.omni.conf` | the repo's file |
| 6 | [Project settings](../project-settings/) | yours, for every session in the project |
| 7 | `OMNI_*` environment variables | per-invocation |
| 8 | CLI flags and `-c` | highest |

An [organization policy](../organization-policy/), if your machine has one, is applied
after all of these, and none of them can loosen it.

`omni init` writes a single `omni.conf` holding everything, with per-agent
settings in `[agents.<name>]` tables. That is the only place a per-agent
setting lives.

One exception to the per-key deep merge: a `[[route]]` list does not merge
across layers. A layer that declares any rules replaces the list, because
rules are ordered and first-match-wins, and there is no order between two
files' lists a reader could predict.

Layer 5 is read from the working directory **only**. omni does not walk up
parent directories: you should be able to tell what omni will do by looking at
one directory. It may set only two keys, `read_only` and `policy` — see
[Per-project config](../per-project-config/).

Layer 6 is the settings of the project a session belongs to, which omni keeps with
the project's record and you change with `omni project config`. They beat the repo's
file, as they're your own choice and not something checked in, and use this file's
names. A few keys only ever tighten whatever layer is higher (`read_only`, a denied
tool, the network turned off here), and some stay global: see
[Project settings](../project-settings/).

## Global keys

```toml
[defaults]
# off | record
#   off     passthrough, no proxy involvement beyond forwarding
#   record  intercept: apply rules, and allow recording (default)
# [[route]] rules apply whenever they exist and mode is not "off".
mode = "record"

record.enabled = false         # write sessions to ~/.omni/sessions; off by default
redact = true                  # strip Authorization / x-api-key / *-api-key
```

Those three keys are the whole of `[defaults]`. omni deliberately has no key
for a feature it cannot perform yet.

`mode` and `record.enabled` are separate switches on purpose. Interception
and routing leave nothing behind; recording writes your prompts — and the
source code and secrets they carry — to disk. Making one imply the other
would mean either disabling routing for everyone or recording for everyone,
so recording opts in on its own (`omni --record <agent>` for a single run).

The proxy binds loopback only, on a free port unless you pin one for an agent with
`listen_port`. omni holds live credentials while it runs, so a non-loopback bind is
refused outright rather than made a setting.

## Backends

Global only. A backend is a destination a routing rule can target; see
[Model routing](../../interception/model-routing/).

```toml
[backends.openrouter]
base_url    = "https://openrouter.ai/api"
api_key_env = "OPENROUTER_API_KEY"   # the variable's name, never the key
api_style   = "anthropic"
model       = "minimax/minimax-m3:free"
```

`api_style` is the wire format the backend speaks. omni speaks three:

| `api_style` | Wire format |
|---|---|
| `anthropic` (the default) | Anthropic Messages, `/v1/messages` |
| `openai` | OpenAI Responses, `/v1/responses` |
| `anthropic-vertex` | Anthropic Messages on Google Vertex AI. See [Claude on Vertex AI](#claude-on-vertex-ai) |

Most servers that call themselves "OpenAI-compatible" (vLLM, llama.cpp, Ollama, LM
Studio and many gateways) speak OpenAI's Chat Completions, `/v1/chat/completions`, which
omni doesn't speak yet; `openai` is Responses only. `chat-completions` and `bedrock`
(Amazon Bedrock's own API) are the names those formats will take, and a config that
uses one now is told it isn't supported yet. A gateway that also serves Responses or
Messages, as OpenRouter does, works with `openai` or `anthropic`.

`api_key_env` names a variable. omni looks it up in its own environment and,
failing that, in `~/.omni/credentials` — a `0600` file that is the one place
a key may be written down. See
[API keys and credentials](../credentials/).

Four more keys apply to native sessions on a backend:

```toml
[backends.gateway]
base_url            = "https://gateway.example.com"
api_style           = "openai"
max_attempts        = 5       # tries at one model call
retry_budget        = "5m"    # all the waiting between those tries
stream_idle_timeout = "10m"   # how long the server can stay silent
api_key_helper      = ["/usr/local/bin/gateway-key", "--profile", "work"]
```

Unset, the first three are as shown. `stream_idle_timeout` covers the wait for the
first byte too, which is the one to raise for a local server that takes a while to
load a model. A native session reads them each run. `omni -c backends.gateway.max_attempts=2
serve` sets one for a daemon's life.

A gateway that serves Claude and GPT models from one URL needs two API styles. `api_style`
stays the backend's default, and a model overrides it in a table under the backend. The
most specific glob wins, and only `omni.conf` can set it:

```toml
[backends.work]
base_url  = "https://gateway.example.com"
api_style = "anthropic"

[backends.work.models."gpt-*"]
api_style = "openai"
```

A native session picks its adapter from its model each time it starts. It keeps its
history in that API's format and omni doesn't translate it, so a session can't change to
a model of the other style. Start a new one. `omni config show` lists each override.

`api_key_helper` is for a gateway with short-lived keys. See
[API keys and credentials](../credentials/#a-command-that-prints-a-key).

### Claude on Vertex AI

A backend whose `api_style` is `anthropic-vertex` calls Claude on Google Vertex AI
directly, with no gateway between. It's for native sessions, and it speaks the same
Messages API as `anthropic`, with the same prompt caching, images and tool calls.

```toml
[backends.gcp]
api_style      = "anthropic-vertex"
vertex_project = "my-project-123"      # required: the Google Cloud project ID
vertex_location = "global"             # optional: global (the default), us, eu, or a region
api_key_helper = ["/opt/homebrew/bin/gcloud", "auth", "print-access-token"]
```

omni builds each request's address from the project, the location and the model, so
`base_url` isn't needed: `global` is `aiplatform.googleapis.com`, `us` and `eu` are
`aiplatform.us.rep.googleapis.com` and `aiplatform.eu.rep.googleapis.com`, and a region
such as `us-east5` is `us-east5-aiplatform.googleapis.com`. A model's name is the one
Vertex uses, such as `claude-opus-5-5` or, for older models, `claude-haiku-4-5@20251001`.
The key is sent as a bearer token. The sign-in is yours: see
[a command that prints a key](../credentials/#claude-on-vertex-ai) for `gcloud`.

A backend is Vertex whole or not at all, so `anthropic-vertex` can't be a
`[backends.<name>.models.<glob>]` style of a backend that speaks another. `vertex_project`
and `vertex_location` are `omni.conf`'s alone, like every backend key.

Vertex doesn't carry everything the Anthropic API does. A request that uses an
`anthropic-beta` header, an image by URL, the MCP connector, a server tool such as web
search, or the Files API is refused before it's sent, with an error that names the
feature. The native loop uses none of them. The ledger prices these models at Anthropic's
own rates, and adds no premium for a region.

## Native sessions

`omni serve` runs native sessions itself: `omni chat --new`, and any client's
`session.create`. Two keys in `omni.conf` say what they run on:

```toml
[native]
model   = "claude-sonnet-5"  # a session that names no model, and whose project doesn't
backend = "local"            # one of your [backends], on this machine
```

A session's model is the one it was created with, then `native.model` as the layers
have it, project settings included, then the `model` of the backend `native.backend`
names. A session whose model came from its project's settings follows them: change
`native.model` there and it runs on the new model from its next turn, and logs that it
did.

### Child sessions

A native session can start child sessions with its `spawn` tool, and they can start
their own. Limits apply to the whole tree:

```toml
[native]
max_depth = 2             # levels below a session; 0 turns spawn off
tree_max_tokens = 10000000 # what a tree can spend, with a cached read as a tenth
tree_max_minutes = 60     # how long child sessions can run without a break
tree_max_tasks = 8        # how many child sessions and background commands can run at once
```

When a tree goes over a limit, its child sessions stop at their next model call and
no new ones start. Their logs are kept, and the session at the top carries on, so you
can ask it what happened. Cancelling a session cancels everything below it, and a turn
that's interrupted cancels the child it was waiting for.

A child with `background` set runs by itself while the session that started it goes on,
and survives a daemon restart. `wake` says what it can start a turn with: `on_result`,
its result or a question, which is the default, `on_event`, anything it sends, or
`silent`, nothing, so that what it sends waits for the session's next turn. These turns
count against the tree: when it's out of budget or full, what a child sent waits for
you, and is there at your next message.

A child with `worktree` set gets its own git worktree under `.omni/worktrees/` at the
top of the repository, on a branch of its own, and can't write the checkout it came
from. If the worktree can't be made, the spawn fails: it never falls back to the
shared workspace. Merging the branch back is up to you, and so is removing the
worktree, with `git worktree remove`.

### Model capacity

Separate sessions can share one key, so omni limits how many model requests each
provider account takes at once, across every native session on the machine:

```toml
[native]
max_inflight = 8      # any account, and the default

[native.provider_max_inflight]
anthropic = 4         # one account: anthropic, openai, or a [backends] name
```

A request holds a slot only while it runs, so a session waiting on a tool or a person
holds none. When an account is full, the session a person is waiting on goes first,
then sessions working by themselves, then subagents, with slots shared fairly across
session trees. A queued session shows as `waiting_for_capacity`, and can still be
interrupted.

A 429 pauses that account for every session, for as long as `Retry-After` says, and
the requests waiting afterwards go a few at a time. A new limit applies from a
session's next run.

### Native sessions run on a key you add

A native session calls Anthropic's or OpenAI's API with a key you added to omni, and
no other:

```sh
omni key add anthropic
```

That asks for the key at the terminal, keeps it in your OS keychain, and enables it
for the project you're in. See
[Your own API key](../credentials/#your-own-api-key-for-native-sessions) for where it's
kept, which projects it covers and how to remove it. The desktop app does the same
from its settings.

The model's name picks the API: `claude*` is Anthropic's, and `gpt*`, `codex*`,
`o1*`, `o3*` and `o4*` are OpenAI's. A subscription sign-in is never used: not
`ANTHROPIC_AUTH_TOKEN`, and not a Claude or ChatGPT sign-in pasted in as a key.

A server on this machine needs no key. A `native.backend` whose `base_url` host is a
loopback address, with no `api_key_env`, runs as it is:

```toml
[native]
backend = "local"

[backends.local]
base_url  = "http://127.0.0.1:11434"
api_style = "openai"
```

Every other key is still refused, with a `session_cannot_run` notice saying why:

- A key in the daemon's environment or `~/.omni/credentials`, such as
  `ANTHROPIC_API_KEY`. It may be there for something else, and was never given to omni
  for this. Add it with `omni key add` instead.
- A `native.backend` that isn't on a loopback address, or that has `api_key_env` or
  `api_key_helper`, even on a loopback address, because omni can't tell a key that's
  real from one that isn't, or what the server does with it. A helper isn't run.
- A gateway that gets its key from a helper program or has a client certificate.

A gateway on a key you saved for it, in the app or with `omni gateway add`, is used:
saving it is how you gave it to omni. Your organization's policy can still refuse real
credentials.

Only an address counts as loopback: `127.0.0.1`, `[::1]` and the like. A name
doesn't, not even `localhost`, so write the address.

Agents you run through omni aren't affected: `omni claude` and `omni codex` use
your credentials as before.

`native.allow_real_credentials` lets those other keys through too, for testing a
provider or a gateway on purpose:

```toml
[native]
allow_real_credentials = true  # off by default. Leave it off.
```

It can only be set in `~/.omni/omni.conf`. A repo's `.omni.conf`, an environment
variable and a client can't set it. Each run it lets through logs a
`real_credentials_allowed` notice in the session first. A key in the environment
can reach more than omni: use `omni key add` unless you're testing.

It lifts this hold and nothing else. In particular it never changes what omni's browser
may be used for, on a hosted model or any other: see
[Servers omni ships](../../sessions/mcp-servers/#servers-omni-ships).

With it on and no key added for the provider, the key comes from `ANTHROPIC_API_KEY`
or `OPENAI_API_KEY`, in the daemon's environment or in `~/.omni/credentials`. A key you
added with `omni key add` wins over both, for the projects it covers.

### Where the keys apply

With `native.backend`, every native session calls that backend, whatever the model
is called. Any model whose name doesn't pick an API needs it.

A repo can't set the `[native]` keys: where a session's prompts go is not a repo's to
decide. [Project settings](../project-settings/), which are yours, can set some of
them.

The daemon reads these on every run, so a change needs no restart. A session that
can't run is still created, and says why in its log with a `session_cannot_run`
notice, as soon as it exists and each time it is given input. What it was sent
waits, and runs on `session.resume` or the next message once the problem is fixed.

## Command environment

A command a native session runs doesn't get omni's environment. It gets a short list
of variables from it:

```
PATH USER LOGNAME SHELL TZ TERM COLORTERM NO_COLOR LANG LC_ALL LC_CTYPE
PAGER MANPAGER GIT_PAGER GH_PAGER EDITOR VISUAL GIT_EDITOR GIT_TERMINAL_PROMPT
```

omni then sets `HOME`, `TMPDIR`, `XDG_CACHE_HOME`, `GOCACHE`, `npm_config_cache`,
`PIP_CACHE_DIR`, `GIT_CONFIG_GLOBAL` and `OMNI_SANDBOX` itself, pointing at the
session's scratch directory. A folder holding only a link to the running omni goes first
on `PATH`, unless `PATH` already finds that same omni first, so `omni` in a command is
the daemon's own (the app's copy, for the desktop app), not an older one your shell
finds first. Only that one program is opened to commands, not the rest of its folder.
An omni in a folder the session can write, such as one built in the folder it works
on, is left out, and commands get `PATH` as it came. Claude Code and Codex sessions
get the omni that started them first on `PATH`.

A command with network also gets `HTTP_PROXY`, `HTTPS_PROXY` and `ALL_PROXY`, in upper
and lower case, pointing at the session's proxy, and any other proxy setting is taken away: see
[Network for commands](../permissions/#network-for-commands). A list
says what to keep, rather than what to drop, because
no pattern catches every name a credential goes by. `[sandbox.env]` changes the list:

```toml
[sandbox.env]
inherit = ["JAVA_HOME", "GOPATH"]   # keep these too
exclude = ["LC_*", "EDITOR"]        # drop these, by name or glob

[sandbox.env.set]                   # give every command these
GIT_AUTHOR_NAME = "Your Name"
```

A variable is inherited, then excluded, then set, so `exclude` beats `inherit` and `set`
beats `exclude`. `exclude = ["*"]` leaves only what `set` adds and what omni sets.

`inherit` takes names and not patterns, and there's no way to inherit everything,
because a pattern can't say what it will catch on another machine.

Some variables can't be given to a command by any setting. Naming one is an error in
`omni config check`, and it's left out while the rest of the table still applies:

- A name holding `KEY`, `TOKEN`, `SECRET`, `PASSWORD`, `PASSWD` or `CREDENTIAL`, or
  with `AUTH` as a word.
- A variable a backend's `api_key_env` or `~/.omni/credentials` names, and one holding
  the same value as those, or as `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN` or
  `OPENAI_API_KEY`. An inherited value shaped like a key is left out too.
- `LD_*`, `DYLD_*` and `GLIBC_TUNABLES`, which change how programs load. The environment
  also reaches the sandbox's own wrapper, which runs outside the sandbox.
- `BASH_ENV` and `ENV`, which run code when a shell starts.
- `OMNI_*`, and the variables omni sets itself.

A value shaped like a key is refused as it is anywhere in config. Anything a command
can see, the model can read, so don't use `set` for something you want kept from it.

`omni config show` lists these keys with where each came from. A repo can't set them,
and neither can an `OMNI_*` variable; [project settings](../project-settings/) can. The
daemon reads them on every
run, so a change applies from a session's next run. `omni serve -c` takes them too,
with commas between a list's items: `-c sandbox.env.inherit=JAVA_HOME,GOPATH`, or
`-c sandbox.env.set.NAME=value`.

## Machines that are already isolated

Some machines can't run omni's sandbox: a container without user namespaces, or a Mac
session that is already inside a sandbox. There, native sessions can't run commands,
and `omni status` says why. If the machine is itself a sandbox you trust, such as a
container made for this, you can tell omni so:

```toml
[sandbox]
external = true
```

**This turns off omni's sandbox for commands.** A command can then reach anything the
machine lets it: files outside the session's folders, your keys if they're on that
machine, and the network. Only the machine's own isolation holds it. Don't set this on
your own computer.

What still holds: commands get the short list of environment variables above, and
omni's own `read` and `edit` tools keep to the session's folders and stay away from
keys and omni's own files. A command that asks for more access is still put to you, and
the question says that omni keeps nothing closed.

It's never turned on for you, even when the sandbox fails. Only `omni.conf` can set
it: not `omni serve -c`, a repo's `.omni.conf`, or an `OMNI_*` variable. It applies to
sessions that start while it's on, and goes on their record, so a client shows their
folders as held by the machine (`folderEnforcement: external`) rather than by omni's
sandbox. Turning it off again puts later runs of those sessions back in the sandbox.
Each run of such a session starts with a `sandbox_external` notice saying commands
aren't sandboxed, and the daemon logs every session that starts this way.

## MCP server limits

Native sessions get their MCP servers from `.mcp.json`, your Claude Code settings and
`native.first_party_servers`. A `[mcp.<id>]` table limits one of them, for you, by name:

```toml
[mcp.github]
enabled_tools = ["search", "read"]   # the only tools it can offer
disabled_tools = ["read"]            # taken away after that
tool_timeout = "2m"                  # how long one request gets

[mcp.docs]
enabled = false                      # gone from every session
```

A tool that's off isn't offered to the model, and is refused if the model names it, with
nothing sent to the server and nobody asked. That holds if the server changes its list
later. A server that's off isn't in a session at all, even if its entry says `required`.

`enabled_tools` and `disabled_tools` are exact names, because a pattern can't say what a
server will offer next week. `[]` in `enabled_tools` is no tools. They cover tools only,
so a server's prompts and resources stay available until the server is off. A pattern is
an error in `omni config check`: left out of `enabled_tools`, which leaves that list
narrower, and in `disabled_tools` it turns the server off until it's fixed, since what
it was meant to stop can't be told.

`tool_timeout` runs from `1s` to `1h`. It can go past the default of `5m`, but not past
a timeout the server's own entry sets. Once a server turns a call into a task, the task
has its own limit of an hour.

A table can only take away. It can't add a server, start one, skip an approval or make
usable a server that isn't, and naming a server nobody has configured does nothing, so
`omni config check` can't tell you about a misspelled name. A table goes by the name, so
it applies wherever that name comes from, and a server under a different name is a
different server.

`omni config show` lists these keys with where each came from. A repo can't set them,
and neither can an `OMNI_*` variable; [project settings](../project-settings/) can only
narrow them. If `omni.conf` can't be read, a
session has no servers, rather than every one you turned off. The daemon reads these
when a run first needs its servers, so a change applies from a session's next run.
`omni serve -c` takes them too, with commas between a list's items:
`-c mcp.github.enabled_tools=search,read`. Wrapped `claude` and `codex` sessions keep to
their own settings.

## Budgets and circuit breakers

`[budget]` says what sessions may spend, native and wrapped. Each key is its own limit,
and model-spending limits are unset unless you set them. Peer-delivery limits have
[defaults](#peer-message-limits):

```toml
[budget]
session_max_tokens  = 2000000   # one session: a native tree, or one run of claude or codex
session_max_dollars = 5.0
day_max_tokens      = 20000000  # every session on this machine, until local midnight
day_max_dollars     = 25.0
session_max_minutes = 120       # how long one run of claude or codex may go
```

omni checks these before every model call, so spending stays within one call of a limit,
and a change applies at once. Sessions running at once can each make a last call past a
day's limit, because a call's cost isn't known until it ends.

What each cap does:

| Cap | Native session | Wrapped `claude` or `codex` |
|---|---|---|
| `session_max_tokens`, `session_max_dollars` | The session and every session below it, for as long as it lasts | This run of the agent, its own subagents included, from when omni started it. The next run starts from zero |
| `day_max_tokens`, `day_max_dollars` | Every session on this machine, native and wrapped, on the local calendar day. A day starts at local midnight, and a call counts on the day it ended | The same |
| `session_max_minutes` | Not used: a turn is bounded by `native.max_steps`, and children by the tree's `tree_max_minutes` | Minutes since omni started the agent, whether or not it is making calls |
| Loop detection (always on) | Not used: each step of a native turn sends a longer request than the last | The same request sent 5 times in 10 minutes, each time after an answer, is a loop: the fifth is refused. What changes on every call (`metadata`, `user`, `prompt_cache_key`, `client_metadata`, `safety_identifier`, `stream_options`, and Claude Code's billing hash) is left out of the comparison. A request sent again after an error is a retry, and doesn't count |

Tokens count as `tree_max_tokens` does, with a cached read as a tenth, for both kinds of
session. Dollars are list prices from the table built into omni, so on a subscription
they're an estimate. Every call is counted once: wrapped agents' proxies and the daemon
write what each call spent to one day ledger in omni's run directory, and a native
session's tree limits never count a wrapped agent's calls.

### When a cap trips

A trip is sticky: every later model call of that session is refused until you clear it,
and the log gets a `breaker_tripped` notice (`budget_exceeded` for a native session) that
names the cap, its limit and what had been reached.

- **A wrapped agent** gets an error in its provider's own shape, an HTTP 400 that Claude
  Code and Codex show and don't retry. Nothing is sent to the model. omni flushes the
  recording, and if no one clears the trip within a minute, it stops the agent: the
  agent gets SIGTERM, then a kill, and the log gets a `breaker_stopped` notice. Everything
  the agent did up to the trip stays: its recording, its log and its files.
- **A native session** stops at its next model call, with everything it did kept. It
  goes on from its next message once there is room.

`omni breaker` lists the sessions a breaker stopped. Only a person can clear a trip, from
a terminal:

```sh
omni breaker clear <session> --allow 500000   # a one-off allowance on top of the limit
omni breaker clear <session> --limit 10       # a new limit, here $10, for the rest of the session
```

The amount is in the cap's unit: tokens, dollars, minutes, or identical requests. For
the loop, `--allow` starts its count again. A clearance is for that one session (a
native one's whole tree) and is gone when it ends; `omni.conf` is unchanged. The log
gets a `breaker_cleared` notice saying who cleared it and how. Raising the limit in
`omni.conf` lifts a native session's trip too, and a day's trip clears at midnight.

A dollar limit counts only what omni can price. A call to a model omni has no price
for, such as a local model under a name of its own or a model on a company gateway,
adds nothing to the dollar limits and isn't refused for them. Its tokens still count
towards the token limits, so use a token limit to cap such a model, or give it a price
(see [Model prices](#model-prices)).

Otherwise, if a limit can't be measured, it trips rather than letting the session spend:

- An answer that reported no tokens trips the token limits. A failed call that
  reported nothing costs nothing.
- If what sessions spent today can't be read, the day limits trip.
- If `omni.conf` can't be read, or a limit is 0 or less, every native session stops and
  no wrapped agent starts until that's fixed. `omni config check` reports the bad value.

A wrapped agent that streams over a WebSocket rather than HTTP isn't metered per call.

### Model prices

omni knows the list prices of Anthropic's and OpenAI's models. It prices a model by its
maker's own name, whatever a gateway or a cloud calls it: OpenRouter's
`anthropic/claude-opus-4.6` and `openai/gpt-5.5`, Bedrock's
`us.anthropic.claude-sonnet-4-5-20250929-v1:0` and Vertex's `claude-haiku-4-5@20251001`
all cost what Anthropic or OpenAI charge. A name with a gateway's tag, such as
`openai/gpt-oss-120b:free`, isn't priced that way, since the tag can change the price.

For models on OpenRouter, omni takes the prices from OpenRouter's own list of models,
which it reads when you test the gateway or refresh its models, and keeps with the gateway.
A price from that list comes before the maker's. If you added OpenRouter with an earlier
version, refresh its models once. A model's replies never set its price.

For any other model, or a gateway that charges something else, set a price in
`omni.conf`, in dollars per million tokens:

```toml
[models."qwen/qwen3-coder*"]
price_input       = 0.3
price_output      = 1.2
price_cache_read  = 0.03    # optional
price_cache_write = 0.375   # optional

[models."my-local-model"]
price_input  = 0             # a model that costs nothing
price_output = 0
```

A price from `omni.conf` comes before omni's own, for every date. `price_input` and
`price_output` go together, and the most specific glob that sets both is the price, as
for the other `[models]` keys. Budgets, `omni report` and the cost a session shows all
use it from the next time `omni.conf` is read. Project settings can't set a price.

### Setting a cap when you add a key

The first key you add, with `omni key add` or in the app, shows what `[budget]` allows
and offers a daily cap in dollars. That cap is `budget.day_max_dollars`, kept in
omni's own settings (`~/.omni/settings.d/app.toml`), not in `omni.conf`. Change it
later with `omni key cap 10`, or take it away with `omni key cap none`. If `omni.conf`
sets `budget.day_max_dollars`, that wins, and omni says to change it there. Prices are
list prices, so give the key a spending limit in your provider's console as well.

A repo has no say in what your account spends, and `OMNI_*` can't reach `[budget]`.
[Project settings](../project-settings/) can set the spending caps for one project.
`-c` takes every key, on `omni serve` and on a wrapped agent, as in
`omni -c budget.day_max_dollars=10 serve` or `omni -c budget.session_max_minutes=30 claude`.

## Audit export

An organization can stream an audit trail of messages between sessions, approvals,
taint and what model calls cost to its own collector. It is off unless `omni.conf`
turns it on:

```toml
[audit]
enabled = true
otlp_endpoint = "https://collector.example/v1/logs"   # OTLP/HTTP, JSON encoding
jsonl_dir = "/var/log/omni-audit"                     # rotated JSON Lines files
include_content = false                               # the default
```

Both sinks can be on at once. omni has no S3 or other cloud upload: an
organization ships the JSONL files onward with its own tools (a file is complete
once a newer one exists). Files are `audit-<day>.<n>.jsonl`, or `audit.<n>.jsonl`
with `jsonl_rotate_daily = false`, in a `0700` directory with `0600` files. A new
file starts past `jsonl_rotate_mb` (64 by default) and on each new UTC day. The
OTLP request has `service.name` `omni` and the device's name as `host.name`; each
event is a log record whose body is its kind, with attributes named `omni.*` (and
`gen_ai.*` for the model and its tokens).

Each event has a time, a kind, the session ID, the project ID and the device name:

| Kind | When | Also holds |
|---|---|---|
| `message.sent` | The daemon accepted a message from the session | The receiving session, the pair as a channel, size in bytes, type, hop |
| `message.delivered` | A message landed on the session's log | The sending session, channel, size, type, who vouched for it, whether the sender was tainted |
| `message.refused` | The daemon stopped a message, for a hop, channel or loop limit | Which limit |
| `approval.asked` | A session asked to do something | The approval's ID, what it was about, the tool, the daemon's reason code |
| `approval.granted`, `approval.denied` | Someone, or omni, answered | Who, and whether it was automatic |
| `session.tainted` | A session took in outside content | Which kind (`page`, `peer`, `file`) and where it came in |
| `model.cost` | A model call's usage was recorded | Model, input, output and cache tokens, cost, currency and how it was worked out |

**Content stays out by default.** With `include_content = false`, which is the
default, no event holds a message body, prompt, tool output, file content or answer:
only metadata and sizes. Setting it to `true` adds the words to the events that have
them: a message's body, an approval's title, command and the agent's reason, and a
taint's reason. Whether to is an organization's decision, because those words are
what people and agents wrote to each other.

Whatever the setting, every text field goes through the redaction omni applies to a
recording (credentials in URLs and parameters, authorization tokens), through
anything shaped like a key or token, and through the keys this machine holds, before
it leaves.

**It never holds a session up.** The export reads the session logs after the fact. If
a collector is slow or down, events wait in a buffer of `buffer_events`; a batch is
retried with a growing wait (from half a second to half a minute, six tries), and what
doesn't fit or still fails is dropped and counted. The daemon logs a warning, at most
every 30 seconds, with how many events have been dropped. When the daemon starts it
catches up on what sessions wrote while it was down, and when it stops it sends what
it can in about five seconds. Delivery is at least once: `seq` and `item` identify an
event, so a collector can drop a repeat. Turning the export on doesn't send the
history of sessions that already exist, only what happens after.

The table is global only. A repo's `.omni.conf` can't enable the export, disable it,
redirect it or include content; those keys are ignored with a warning. A value that is
out of range, or an endpoint that isn't an `http` or `https` address, leaves the
export off and is reported when the config is checked. Changes take effect when the daemon starts.

## Retention

`[sessions]` says how long omni keeps what sessions wrote:

```toml
[sessions]
retention_days = 90          # the default
capture_retention_days = 7   # the default
```

omni deletes old sessions on its own. When the daemon starts, and every hour after, it
deletes each session nothing has written to for `retention_days`, with the sessions
below it: its log, its recordings and stored requests, and its checkpoints.
Its address answers "gone" from then on. Stored content no remaining session refers to
goes too. omni says so once, the first time you run it.

A session stays, however old, while anything in its tree is running, followed by a
client such as the desktop app, or waiting for an answer, or if it was left by an agent
that stopped without ending it, which recovery may need. It goes at the first hourly
run after that changes. `omni session gc` does the same as the daemon, at once, and
`--older-than` removes sooner; without `--yes` it lists what would go.

With `retention_days = 0` nothing is deleted for its age on its own, and
`omni session gc` needs `--older-than`. An `omni.conf` that can't be read is taken the
same way until it's mended: omni doesn't delete by a default you may have changed.

A native session's checkpoints, the copies of working files kept to undo with, go after
30 days, or after `retention_days` if that is shorter.

`capture_retention_days` is how long omni keeps what its browser showed a session: page
text, snapshots and screenshots, and the stored requests that carried them to the model.
The daemon removes them once they are older, every hour, whatever you run, even from a
session that is running or that a client follows, and `omni session gc` does too. A
request read after that says it was removed with the page. The session itself stays for `retention_days`,
and so does anything the model copied from a page into its own replies, reasoning,
summaries, commands or edits: those aren't captures. With 0, a
session's captures go as soon as nothing runs it. It's never longer than a
`retention_days` above 0.

`[sessions]` is global, and a repo can't set it. A `retention_days` or
`capture_retention_days` under 0 is refused, and the default stands.

An [organization policy](../organization-policy/#retention) can cap both: then
neither can be longer than its cap, and `retention_days = 0` gets the cap.

## Relays

Relays, and pairing with other devices, are **experimental** and not part of the 1.0
release. The pairing commands need `OMNI_EXPERIMENTAL=1`.

`[relay]` lists the relays the daemon keeps a connection to, so your other devices
can reach this one through them. There are none by default, and with none the
daemon connects to nothing:

```toml
[relay]
urls = ["wss://relay.example.com", "wss://relay-backup.example.com"]
```

Each URL is a relay's `origin`, as that relay is configured. omni reaches relays
over TLS only, so each must be `wss://`, with no user name, password, query or
fragment. omni takes the scheme and host in lower case and drops a `:443`, so
`WSS://Relay.example.com:443` is `wss://relay.example.com`, and that's the origin
the relay must have. You can list up to 8, and none twice. If any URL is refused, the daemon
connects to none of them, and `omni config check` says why.

The daemon receives on every relay listed, so a message waiting on any of them
arrives. It sends on the first one that is connected, in the order listed, and moves
to the next if that one is down or doesn't answer. `omni status --json` shows each
relay's state. See [Self-hosted relay](../self-hosted-relay/#connect-your-devices)
for what the daemon does with the connection.

`[relay]` is global, and a repo can't set it. A change takes effect when the daemon
starts again.

## Per-agent config

Per-agent settings go in an `[agents.<name>]` table:

```toml
[agents.claude]
mode = "record"

# binary = "/Users/me/.local/bin/claude"   # pin a version or a local build

# Routing rules: ordered, first match wins.
[[agents.claude.route]]
match   = "claude-haiku-4-5*"
backend = "openrouter"

[[agents.claude.route]]
match = "claude-opus-*"
model = "claude-sonnet-5"
```

An agent table can also add environment variables for the agent. They never override
omni's own steering variables (`ANTHROPIC_BASE_URL` and friends):

```toml
[agents.claude.env]
ANTHROPIC_LOG = "debug"
```

A repo's `./.omni.conf` can't set any of this. [Project settings](../project-settings/)
can set `mode` and `[[route]]` for a project.

Rules look only at the model the agent asked for, which keeps routing the same from
one request to the next and so keeps the prompt cache. See
[Model routing](../../interception/model-routing/).

:::note[The generated tables override nothing]
The `[agents.claude]` table that `omni init` writes is comments only, so `omni claude`
inherits every value from `[defaults]` until you uncomment something.
`omni --dry-run claude` shows what is in effect and which layer set it.
:::

## Environment variables

The `[defaults]` and per-agent keys can be set as `OMNI_<PATH>`, with `__` for
nesting. Other tables, such as `[native]` and `[budget]`, can't:

```sh
OMNI_HOME=/tmp/omni-test
OMNI_MODE=off
OMNI_REDACT=false
OMNI_AGENTS__CLAUDE__MODE=record
```

`OMNI_HOME` is special: it relocates the whole tree, and is the supported way
to keep omni's state somewhere other than `~/.omni`. The full mapping rules,
including what the environment cannot set, are in
[Environment variables](../environment-variables/).

## Validation

`omni config check` validates semantics, not just syntax, and everything it
checks is also checked before a child process launches — failing after the
agent has started is much worse than failing in five milliseconds.

- Unknown keys are an error, with a suggestion for near-misses. Silently
  ignoring a typo'd key means your config does nothing and you cannot tell.
- A `[[route]]` list on an agent whose wire format omni cannot rewrite is an error
  naming the limitation, not a silent no-op.
- Durations and enum values are parsed and reported by key, with the file and
  line that set them.
- [Permission rules](../permissions/) are read from the
  [organization policy](../organization-policy/), `~/.omni/policy` and `.omni.conf`
  in the current folder. A bad one is an error
  naming its file and line, instead of a session that won't start.

Two problems are fatal — omni refuses to load at all, rather than warning:
any value anywhere in config that looks like an API key or bearer token, and
a `~/.omni/credentials` file whose permissions let anyone but you read it.
Every key and its default is listed in the
[config schema](../../reference/config-schema/).

When something is surprising, `omni config show` annotates each effective
value with the layer that set it, which answers "why is omni doing that?".

## Peer message limits

Native agents and wrapped Claude Code or Codex sessions share the same daemon delivery
guards for direct messages, questions, answers and results. Set these global limits in
`~/.omni/omni.conf` (or override them for a daemon run with `omni serve -c`). A repository,
agent configuration, environment variable or message cannot change them. Every value
must be a positive integer; invalid configuration stops delivery.

```toml
[budget]
message_max_hops = 32
channel_day_max_messages = 1000
channel_day_max_tokens = 1000000
message_max_bytes = 65536
# Experimental, for paired devices:
wake_day_max_wakes = 10      # a paired device's wakes of your sessions, a day
wake_day_max_tokens = 100000 # what those wakes may spend, a day
```

The daemon records `hop` on the `peer_message` delivery, outside the sender's envelope.
A message started by a person has hop 0. A response or forward adds one to its incoming
hop. Peer inbox deliveries and parent task input preserve that depth; a zero hop may
be omitted in serialized logs for compatibility with older entries. To prevent an agent
resetting the chain by omitting `reply_to`, omni conservatively
uses the highest hop received since the sender's latest human input, including unread
messages. Explicit replies also retain the ancestry of the referenced message, even
across human input. Claims in message text, metadata or supplied IDs have no authority.
Hop 32 is allowed by default; hop 33 is refused, the sender hears why, and both sessions'
logs and the daemon log record the refusal. New human input starts a fresh implicit
chain; it does not clear a channel trip.

A channel here is the unordered pair of session IDs. This version has no separately
named channels. Both directions, all message types and all topics share one daily
allowance, so renaming a session or switching topics cannot evade it. The daemon admits
at most 1,000 messages and 1,000,000 tokens per channel per local calendar day by default.
Because peers do not provide trustworthy tokenizer counts, each encoded UTF-8 byte of
the envelope is charged as one token, a conservative upper bound rather than model
usage. A message that would exceed either allowance is refused before delivery.
Retries with the same sender, message ID and contents count once. Admission reserves
budget before the recipient write; a failed recipient write keeps that reservation.

Loop detection is always on: the fifth repeated round trip (the tenth alternating
message) within ten minutes trips the channel. Each session may repeat different words
from its peer; both sides must keep repeating their own words. Comparison ignores case,
whitespace, timestamps, UUIDs, hex IDs, common message/session/request ID prefixes and
explicit `id`, `message_id` or `request_id` values. Substantive changes, including normal
numeric progress, break the repetition. The trip records both session IDs. Conversations
making progress still have the hop and daily limits.

Channel trips use the existing breaker store and appear in `omni breaker` with kind
`channel` and a `channel-…` ID. The channel's append-only audit log retains admitted
payloads, refused payloads, hop counts and clearances in the protected breaker directory,
regardless of recording settings. Both session logs also retain trip and clearance
notices. Trips survive daemon restarts and midnight: daily counts roll over, but a trip
never clears itself, even if the configured limit is raised.

Only a person at a terminal can clear one, through the same CLI as other breakers:

```sh
omni breaker
omni breaker clear <channel-id> --allow 100
omni breaker clear <channel-id> --limit 2000
```

For a message or token cap, a new limit replaces that day's cap and an allowance adds
to it for that day. It must leave room for the next message. For `message_loop`,
`--allow 1` starts loop observation again; `--limit N` also changes the number of repeated
round trips required (at least two) for that channel. Clearances are recorded with who
gave them and take effect on the next attempted delivery. Agents have no clearing tool
or API and their sandboxes keep them out of the breaker directory. If the store cannot
be read or written, delivery fails closed and existing logs are preserved.

### Outbound checks

Before any message leaves a session (a chat, question, answer, share, review or a
child's result, from a native session or a wrapped one through the bridge), the daemon
runs three checks of its own. They come after policy, so a rule that lets a session
send without asking a person skips the person, never these.

- **Secrets are taken out.** omni looks for the same credentials it takes out of command
  output (API keys and tokens of the usual shapes, JWTs, private keys, `bearer` and
  `basic` credentials, values given to names like `password` or `api_key`, and the
  values omni knows are secret), plus header lines that carry a credential, such as
  `Authorization:` or `x-api-key:`, and credentials in URLs (`user:password@host`, and
  query parameters like `key=` or `access_token=`). Each one is replaced with a marker
  that names its kind, such as `[redacted github token]`, and the rest of the message
  goes as it was. The sender's tool result lists what was taken out, by kind and count,
  under `redacted`, and its log gets a `message_redacted` notice saying the same. No log
  is given the secret itself. A message with nothing to take out goes byte for byte.
- **Refs stay in scope.** Every entry in a message's `refs` is taken as a path, unless it
  is a URL (`file://` counts as a path). A relative path is relative to the sender's
  first folder, and links are followed. The message is refused if the path is outside
  the sender's folders or outside the recipient's, if it is written from a home
  directory with `~`, or if it looks like it holds credentials wherever it is: `.env`
  and `.env.*`, `*.pem`, `*.key`, SSH keys named `id_*`, files such as `credentials`,
  `.netrc` or `.npmrc`, and anything under `.ssh`, `.aws`, `.gnupg`, `.kube`, `.docker`
  and the like. omni doesn't read or attach a ref's content: this keeps a session from
  pointing another at what it shouldn't read.
- **Messages have a size limit.** `budget.message_max_bytes` bounds one message, encoded,
  at 65536 bytes by default. It can be set lower, not higher. A larger message is
  refused, and the sender is told to send less or refer to a file.

A refusal is an error to the sender, which names both sessions, and goes on the sender's
log as a `message_refused` notice and in the daemon log. Nothing reaches the recipient.
A setting for `budget.message_max_bytes` that is not between 1 and 65536 stops every
message until it is fixed.
