---
title: Config schema
summary: Every configuration key — type, default, where it may be set, and its
  environment variable.
last_updated: 2026-12-07
related:
  - ../configuration/configuration-file/
  - ../configuration/environment-variables/
  - ../reference/cli/
---

# Config schema

Every key omni recognizes. Anything not on this list is an unknown key: it is
reported, with a suggestion if it is close to a real one, and ignored.

The **Scope** column says where a key may be set:

- **global** — `~/.omni/omni.conf` under `[defaults]`
- **agent** — `[agents.<name>]` in `omni.conf`
- **project** — your [project settings](../../configuration/project-settings/)

A repo's `./.omni.conf` may set only `read_only` and `policy`, both lists of strings
that can only take access away. See
[Per-project config](../../configuration/per-project-config/).

## Top level

| Key | Type | Default | Scope | Environment |
|---|---|---|---|---|
| `mode` | `off` \| `record` | `record` | global, agent, project | `OMNI_MODE` |
| `record.enabled` | bool | `false` | global, agent | `OMNI_RECORD__ENABLED` |
| `redact` | bool | `true` | global, agent | `OMNI_REDACT` |
| `binary` | string | agent's own | agent | `OMNI_AGENTS__<NAME>__BINARY` |
| `upstream` | string | agent's own | agent | `OMNI_AGENTS__<NAME>__UPSTREAM` |
| `listen_port` | integer, 1024 to 65535 | any free port | agent | `OMNI_AGENTS__<NAME>__LISTEN_PORT` |
| `chatgpt_routing` | bool | `false` | agent (`codex` only) | `OMNI_AGENTS__CODEX__CHATGPT_ROUTING` |

`listen_port` pins the proxy's loopback port, for an agent you point at a fixed URL.
On macOS, while the proxy runs, a command omni runs with full access can't use that port
number on any machine (see Permissions).
`chatgpt_routing` sends the model calls of a Codex signed in with ChatGPT through omni.
The other tables are below.

`mode`:

- `off` — forward only; no rule is applied and nothing can be recorded.
- `record` — intercept: apply any `[[route]]` rules, and allow recording.

There is no `route` mode. Routing is on whenever you have written rules —
a rule you wrote is a rule you meant.

`record.enabled` is what actually writes a recording to `~/.omni/sessions`, and
it is **off by default**. It is deliberately separate from `mode`: routing
leaves no trace of your traffic, but a recording holds the prompts your agent sent — source
code and secrets from your working directory included — so it is opt-in on
its own. Recording needs both: `mode` not `off`, and `record.enabled` true.
`omni --record <agent>` sets it for one run.

`redact` strips `Authorization`, `x-api-key` and `*-api-key` headers from
recorded traffic. It does **not** sanitize bodies — see
[Redaction](../../sessions/redaction/).

## `schema`

`schema = 1`, at the top of `omni.conf` before any table, says which settings the
file is written for. `omni init` writes it. A file without it is schema 1.

An omni older than the file reports a setting it doesn't know as a warning and
ignores it, so going back a release doesn't stop every launch. In a file for
this omni's schema, or an older one, an unknown setting is still an error: it is
most likely a typo. Each release that adds settings raises the number.

## Experimental keys

A key marked **Experimental** belongs to a feature outside the 1.0 promise: a
minor release may rename, move or drop it, and keeps reading the old name with a
warning when it does. `omni config show` ends its line with
`(experimental)`. They are `native.local_ocr`, `native.local_ocr_gpu`,
`native.mcp_script`, `native.recorded_skills`, and the caps for paired devices
and channels: `budget.wake_day_max_wakes`, `budget.wake_day_max_tokens`,
`budget.channel_day_max_messages` and `budget.channel_day_max_tokens`.

## `[native]`

A repo can't set these, and neither can an `OMNI_*` variable.
[Project settings](../../configuration/project-settings/) can set some of them. See
[Configuration file](../../configuration/configuration-file/#native-sessions).

| Key | Type | Default | Notes |
|---|---|---|---|
| `native.model` | string | none | The model of a session that names none, and whose project doesn't |
| `native.backend` | string | none | A `[backends]` name for native sessions to call. It must be at a loopback address, with no `api_key_env`, or be a gateway with a saved key, unless `native.allow_real_credentials` is on |
| `native.allow_real_credentials` | bool | `false` | Lets native sessions use a key from the daemon's environment, `~/.omni/credentials` or a backend, and logs each run that does. A key you add with `omni key add`, or save for a gateway, doesn't need it. See [Native sessions](../../configuration/configuration-file/#native-sessions) |
| `native.first_party_servers` | list of strings | `["omni.browser"]` | Servers omni ships that native sessions get: `omni.browser` is the one so far, on by default. `[]` turns it off. Only `omni.conf` can set it. See [Servers omni ships](../../sessions/mcp-servers/#servers-omni-ships) |
| `native.browser_headed` | bool | `false` | Shows omni's browser in a window, which you can watch and take over, instead of running it with none. Below the `signed_in` level the browser runs with none anyway. Only `omni.conf` can set it. See [The browser](../../sessions/mcp-servers/#the-browser) |
| `native.local_ocr` | bool | `false` | **Experimental.** Lets `omni doc look` read a PDF's scanned or untrustworthy pages with TeleOCR (Apache-2.0, 1.33 GB) on this machine, so the pages don't leave it. `omni ocr fetch` downloads the model after saying what it fetches and asking, and checks each file's hash; it runs in a `llama-server` you install, and `omni ocr status` checks that it loads. Off by default: omni ships only the reader for PDFs a computer made, and without this a session's model reads such pages as pictures, if it takes images. Only `omni.conf` can set it. |
| `native.local_ocr_gpu` | bool | `false` | **Experimental.** Lets the OCR model `native.local_ocr` turns on use the GPU through Metal on a Mac: about 15 s a page instead of about a minute, and less memory. It does this by letting the model's sandbox open the GPU's driver and reach Apple's Metal shader compiler, a system service that runs outside the sandbox; nothing else omni runs gets either. No effect on Linux. Only `omni.conf` can set it. |
| `native.mcp_script` | bool | `false` | **Experimental.** Gives native sessions `mcp_script`, one tool whose argument is JavaScript that calls any of the session's MCP servers in one go: `_browser` for omni's browser, `_doc` for documents, and every other server by its name. Each call in a script is judged exactly as a call of its own: policy, the taint gate, and a question to you mid-script when one is needed, one step at a time. The script runs on omni's pinned Node, staged with the document engine's runtime (`omni setup documents` installs it), in a sandbox with no network, no files and no secrets, and its memory comes out of the budget document workers share. Off by default; applies from a session's next run. Only `omni.conf` can set it. |
| `native.recorded_skills` | bool | `false` | **Experimental.** Turns on recorded browser skills and the `omni skill` commands, which also need `OMNI_EXPERIMENTAL=1`. Only `omni.conf` can set it |
| `native.subagent_model` | string | the parent's model | The model of a child session that names none |
| `native.image_long_edge` | integer | `1568` | A picture's longer side, in pixels, is scaled down to this before a model is shown it, never up. 200 to 8000. The models omni knows that take more (2576) scale a larger picture down themselves; raise this for them, at more tokens a picture. Applies to pictures shown from then on |
| `native.max_steps` | integer | `200` | Model calls in one turn |
| `native.compact_at_percent` | integer, 1 to 100 | `90` | How full a model's context window can get before a session has to compact |
| `native.max_inflight` | integer | `8` | How many model requests one provider account takes at once, across every native session. See [Model capacity](../../configuration/configuration-file/#model-capacity) |
| `native.provider_max_inflight.<name>` | integer | none | The same for one account, named `anthropic`, `openai` or a `[backends]` name |
| `native.max_depth` | integer | `2` | How many levels of child sessions can be below a session. `0` turns `spawn` off |
| `native.tree_max_tokens` | integer | `10000000` | What a tree of sessions can spend, in tokens, with a cached read counted as a tenth. A session's own spending counts from its first child |
| `native.tree_max_minutes` | integer | `60` | How long child sessions can go on running without a break |
| `native.tree_max_tasks` | integer | `8` | How many child sessions and background commands a tree can have running at once. A person's own turns never count |
| `native.max_skills` | integer | `100` | How many of a project's skills a session is told about. See [Skills](../../sessions/skills/#limits) |
| `native.max_skill_bytes` | integer | `8192` | How many bytes the list of skills can take. It goes with every request |

## `[models.<glob>]`

What native sessions need to know about a model. The name is a glob against the
model's name. Set it in `omni.conf`, with `omni serve -c`, or in
[project settings](../../configuration/project-settings/).

| Key | Type | Default | Meaning |
|---|---|---|---|
| `context_window` | integer | `200000` | Tokens of context the model takes |
| `max_output_tokens` | integer | `16000`; no limit for OpenAI models | The largest response |
| `reasoning_effort` | string | the model's own | `none`, `minimal`, `low`, `medium`, `high`, `xhigh` or `max`, as far as the model's API takes it |
| `thinking` | bool | `true` | Whether a Claude model that takes adaptive thinking (Claude 4.6 and later, Fable, and the same names through a gateway, such as `anthropic/claude-haiku-5.5`) is asked for it, with `thinking: {type: "adaptive"}`. Older Claude models, which think only on a token budget, are asked for none either way. `false` stops omni asking: Claude 4.6 to 4.8 then don't think, but the Claude 5 models and Fable think whatever omni sends, so lower `reasoning_effort` for those instead. `max_output_tokens` covers the thinking and the answer together. Fixed when a session starts |
| `images` | bool | the gateway's list, else the model's name | Whether it can be shown pictures. OpenRouter's list of models says which can, and omni keeps that with the gateway's models. A model that can't is told a picture file's size, dimensions, date taken, camera and place instead |
| `price_input` | number, 0 to 10000 | omni's own price | Dollars per million uncached input tokens. Set it with `price_output`: a table with one and not the other is an error. See [Model prices](../../configuration/configuration-file/#model-prices) |
| `price_output` | number, 0 to 10000 | omni's own price | Dollars per million output tokens |
| `price_cache_read` | number, 0 to 10000 | none | Dollars per million cached input tokens read. Unset means the model sells none, so a cost with any is a floor |
| `price_cache_write` | number, 0 to 10000 | none | Dollars per million input tokens written to the cache |

The `price_*` keys are set in `omni.conf` or with `omni serve -c`, never in project
settings: what a model costs is the same in every project. They go together, from the
most specific glob that sets both `price_input` and `price_output`.

## `[sandbox.env]`

What reaches a command a native session runs. See
[Command environment](../../configuration/configuration-file/#command-environment).
Set in `omni.conf`, with `omni serve -c`, or in project settings, and never from a repo
or an `OMNI_*` variable.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `sandbox.env.inherit` | list of strings | none | Variables to keep from omni's environment, beyond its own short list. Names, not patterns |
| `sandbox.env.exclude` | list of strings | none | Names or globs to drop. It beats `inherit` and omni's list |
| `sandbox.env.set.<NAME>` | string | none | A variable to give every command. It beats `exclude` |

## `[sandbox]`

| Key | Type | Default | Meaning |
|---|---|---|---|
| `sandbox.external` | bool | `false` | Native sessions started while it's on run their commands with no sandbox of omni's, for a machine that is already isolated. Set in `omni.conf` only: not with `-c`, from a repo, or by an `OMNI_*` variable. See [Machines that are already isolated](../../configuration/configuration-file/#machines-that-are-already-isolated) |
| `sandbox.network` | bool | `false` | Native sessions start with their commands' network on, as if you had granted it as they started. Set in `omni.conf`, with `omni serve -c`, or in [project settings](../../configuration/project-settings/). `false` in `omni.conf` is a floor: no project can turn it on |
| `sandbox.writable` | list of strings | none | Project settings only: absolute folders outside the project's that its sessions start able to write. A repo's `read_only` still holds inside them |

## `[mcp.<id>]`

Limits on an MCP server in native sessions, by the server's name. See
[MCP server limits](../../configuration/configuration-file/#mcp-server-limits). Set in
`omni.conf`, with `omni serve -c`, or in project settings (which can only narrow), and
never from a repo or an `OMNI_*` variable.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `mcp.<id>.enabled` | bool | `true` | `false` takes the server away from every session |
| `mcp.<id>.enabled_tools` | list of strings | every tool | The only tools the server can offer. Exact names, not patterns. `[]` is none |
| `mcp.<id>.disabled_tools` | list of strings | none | Tools taken away after that. Exact names, not patterns |
| `mcp.<id>.tool_timeout` | duration | `5m` | How long one request gets, from `1s` to `1h`. It can't go past a timeout the server's own entry sets |

## `[budget]`

What sessions may spend, native and wrapped. See
[Budgets and circuit breakers](../../configuration/configuration-file/#budgets-and-circuit-breakers).
Set them in `~/.omni/omni.conf`: a repo can't set them, and neither can `OMNI_*`.
Project settings can set the first five.
Model-spending caps are unset by default; peer-delivery caps have the defaults below.
`omni key cap` and the app's settings can set `budget.day_max_dollars` in omni's own
settings, under `omni.conf`, which wins.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `budget.session_max_tokens` | integer | none | Tokens a native session and everything below it, or one run of a wrapped agent, can spend, with a cached read as a tenth |
| `budget.session_max_dollars` | number | none | The same in dollars, at list price |
| `budget.day_max_tokens` | integer | none | Tokens every session on this machine together can spend in a local calendar day |
| `budget.day_max_dollars` | number | none | The same in dollars, at list price |
| `budget.session_max_minutes` | integer | none | Minutes one run of a wrapped agent may go, from when omni started it |
| `budget.message_max_hops` | positive integer | `32` | Maximum daemon-assigned hop of a peer message; a human-started chain starts at 0 |
| `budget.channel_day_max_messages` | positive integer | `1000` | **Experimental.** Messages admitted per pair of sessions per local calendar day, both directions and all topics together |
| `budget.channel_day_max_tokens` | positive integer | `1000000` | **Experimental.** Channel payload budget per local calendar day; charges one token per encoded UTF-8 byte as a conservative upper bound |
| `budget.wake_day_max_wakes` | positive integer | `10` | **Experimental.** How often a paired device can wake your sessions, a day |
| `budget.wake_day_max_tokens` | positive integer | `100000` | **Experimental.** What those wakes may spend, a day |
| `budget.message_max_bytes` | integer, 1 to 65536 | `65536` | Largest message one session may send another, encoded; see [Outbound checks](../../configuration/configuration-file/#outbound-checks) |

See [Peer message limits](../../configuration/configuration-file/#peer-message-limits) for causal tracking, loop detection, retained logs and person-only clearing. Zero or negative values fail closed.

## `[sessions]`

How long omni keeps what sessions wrote. See
[Retention](../../configuration/configuration-file/#retention). Global only.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `sessions.retention_days` | integer | `90` | Days after a session last changed before the daemon deletes it on its own, at start and every hour, as `omni session gc` does. 0 turns that off. A native session's checkpoints are kept no longer, and never more than 30 days |
| `sessions.capture_retention_days` | integer | `7` | Days a browser's capture (page text, snapshot, screenshot) is kept, with the stored requests that carried it. 0 removes them as soon as nothing runs the session. Never longer than a `retention_days` above 0 |

## `[audit]`

An organization's audit trail. See
[Audit export](../../configuration/configuration-file/#audit-export). Global only: a
repo's `.omni.conf` can't turn it on, off, or point it elsewhere, and `-c` and
`OMNI_*` can't reach it. The daemon reads it when it starts.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `audit.enabled` | boolean | `false` | Turns the export on. Nothing is sent or written without it |
| `audit.otlp_endpoint` | string | none | Full URL of an OTLP/HTTP logs endpoint, such as `https://collector.example/v1/logs`. JSON encoding. No user name or password in it |
| `audit.jsonl_dir` | string | none | Absolute path of a directory for JSON Lines files |
| `audit.jsonl_rotate_mb` | integer | `64` | Start a new file past this size. 0 turns size rotation off |
| `audit.jsonl_rotate_daily` | boolean | `true` | Start a new file each day (UTC) |
| `audit.include_content` | boolean | `false` | Send message bodies, approval titles and commands, and taint reasons. Off sends metadata and sizes only |
| `audit.buffer_events` | integer | `10000` | Events held for a collector that is slow or down. Past this they are dropped and counted |

## `[relay]`

**Experimental**, like pairing with other devices: not part of the 1.0 release. The
relays the daemon connects to. See
[Relays](../../configuration/configuration-file/#relays). Global only. The daemon
reads it when it starts.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `relay.urls` | array of strings | `[]` | Relays to keep a connection to, in order: each relay's `wss://` origin, with no user name, password, query or fragment. Scheme and host are taken in lower case, without `:443`. At most 8, none twice. Received on all of them; sent on the first that is connected. Empty connects to none. One bad URL refuses the whole list |

## `[backends.<name>]`

Global only. A backend is a destination a routing rule can target.

| Key | Type | Default | Notes |
|---|---|---|---|
| `base_url` | string | required | `https`, or `http` on loopback only. Optional for `anthropic-vertex`, where the location gives the address. |
| `auth_scheme` | string | `x-api-key` | How a native session sends the key to an Anthropic-style backend: `x-api-key` or `bearer`. |
| `api_key_env` | string | — | Name of the variable holding the credential. |
| `api_style` | `anthropic` \| `openai` \| `anthropic-vertex` | `anthropic` | The wire format the backend speaks, and the backend's default: Anthropic Messages, OpenAI Responses, or Anthropic Messages on Google Vertex AI (native sessions only). Must match the agent's. A model can override it: see below. Chat Completions, which most "OpenAI-compatible" servers speak, isn't supported yet; `chat-completions` and `bedrock` are kept for it and for Amazon Bedrock, and are refused as not supported yet. See [Backends](../../configuration/configuration-file/#backends). |
| `models.<glob>.api_style` | `anthropic` \| `openai` \| `anthropic-vertex` | the backend's | The API style one model speaks on this backend. A backend can't mix `anthropic-vertex` with another style. |
| `vertex_project` | string | required for `anthropic-vertex` | The Google Cloud project ID that Claude is called in. |
| `vertex_location` | string | `global` | `global`, `us`, `eu`, or a region such as `us-east5`. |
| `model` | string | — | What to ask this backend for, absent a rule's own. |
| `headers` | table | — | Extra headers on every request to this backend. |
| `max_attempts` | integer | `5` | Tries at one model call. Native sessions only. |
| `retry_budget` | duration | `5m` | All the waiting between those tries. Native sessions only. |
| `stream_idle_timeout` | duration | `10m` | How long the server can stay silent. Native sessions only. |
| `api_key_helper` | list of strings | — | A program and its arguments that print a short-lived key, instead of `api_key_env`. Native sessions only; `omni.conf` only. See [A command that prints a key](../../configuration/credentials/#a-command-that-prints-a-key). |
| `ca_file` | path | — | A PEM bundle of CA certificates, trusted for this backend alone, on top of the system's. Native sessions only. |
| `client_cert_file` | path | — | A PEM client certificate, for a backend that wants mutual TLS. Native sessions only. |
| `client_key_file` | path | — | Its PEM private key: no passphrase, mode `600`, and inside `~/.omni`. |

```toml
[backends.openrouter]
base_url    = "https://openrouter.ai/api"
api_key_env = "OPENROUTER_API_KEY"
api_style   = "anthropic"
model       = "minimax/minimax-m3:free"

[backends.openrouter.headers]
X-Title = "omni"
```

One gateway often serves Claude and GPT models from one URL. Set `api_style` for the
backend, and override it for the models that differ. The table sits under the backend,
not in `[models.<glob>]`, because the same model can speak another format on another
backend. The most specific glob that matches wins, and `omni config show` gives the
style each override sets and where.

```toml
[backends.work]
base_url  = "https://gateway.example.com"
api_style = "anthropic"

[backends.work.models."gpt-*"]
api_style = "openai"
```

Like every backend key, this is `omni.conf`'s alone: a repo's `.omni.conf` can't set it.
A native session chooses its adapter from its model each time it starts. Its history is
kept in its API's own format and omni doesn't translate it, so a session can't move to a
model of the other style: it stops with a message that says to start a new session. For a
wrapped agent, a model whose style isn't the agent's is refused like any mismatch.

`api_key_env` names a variable; it is never the key itself, and a
credential-shaped value anywhere in config is refused at load. The variable
is resolved from omni's own environment first and from `~/.omni/credentials`
second — see [API keys and
credentials](../../configuration/credentials/). It may be omitted only for a
loopback endpoint, or for a backend that resolves to the agent's own
upstream — a remote backend with no credential is an error, because omni
strips the agent's own before forwarding.

## `[[route]]`

An ordered list of rules, first match wins, belonging to an agent
(`[[agents.<name>.route]]`) or a project. Not
settable from the environment.

| Key | Type | Notes |
|---|---|---|
| `match` | string | Required. Glob against the model the agent asked for. |
| `backend` | string | A declared backend, or omit to keep the agent's upstream. |
| `model` | string | Replaces the model. Omit to use the backend's, or leave it unchanged. |

```toml
[[agents.claude.route]]
match   = "claude-haiku-4-5*"
backend = "openrouter"

[[agents.claude.route]]
match = "claude-opus-*"
model = "claude-sonnet-5"
```

Glob syntax is `*` (any run, including `/` and `:`) and `?` (one character);
everything else is literal. A rule must set `backend`, `model`, or both.

In a project's settings these are written `[[route]]`, unwrapped. A layer
declaring any rules **replaces** the list rather than appending — rules are
ordered, and there is no predictable order between two files' lists.

A repo-local `./.omni.conf` can't write rules, or set `mode`: it may only set
`read_only` and `policy`, which take access away. See
[Per-project config](../../configuration/per-project-config/).

## `[env]`

A table of user-chosen keys, so it cannot be set from the environment.

```toml
[agents.claude.env]
# extra environment for the child process
ANTHROPIC_LOG = "debug"
```

`env` belongs to an agent, not to `[defaults]`. It may not be set per
project, and never overrides omni's own steering variables.

## Validation

Two problems are fatal: omni refuses to load, rather than warning and continuing.

- **A credential-shaped value, anywhere.** Any value matching an API-key or
  bearer-token shape is rejected wherever it appears — config files are not a
  place for secrets, and one written there tends to end up in a repository.
- **A `~/.omni/credentials` file that others can read.** Fix it with `chmod 600`.

Everything else — an unknown key (a warning in a file for a newer
[`schema`](#schema)), an invalid enum, a disallowed project key,
a `[[route]]` on an agent that cannot be rewritten —
is collected and reported. Errors fail `omni config check` and abort a launch
before the agent starts; warnings do not.

```sh
omni config check --agent claude
omni config show  --agent claude
```
