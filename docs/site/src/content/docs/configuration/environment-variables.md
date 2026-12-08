---
title: Environment variables
summary: How OMNI_* variables map onto config keys, the __ nesting rule,
  per-agent scoping, and the two keys the environment cannot set.
last_updated: 2026-12-07
related:
  - ../configuration/configuration-file/
  - ../reference/config-schema/
---

# Environment variables

The `[defaults]` and per-agent config keys can be set from the environment. These
variables beat every file and [project settings](../project-settings/), and lose to
CLI flags (see [precedence](../configuration-file/#precedence)), which makes them the
right tool for one shell, one CI job, or one `direnv` block.

```sh
OMNI_MODE=off omni claude
```

## The mapping

Take the dotted config path, uppercase it, replace each dot with `__`, and
prefix `OMNI_`.

| Config key | Variable |
|---|---|
| `mode` | `OMNI_MODE` |
| `record.enabled` | `OMNI_RECORD__ENABLED` |
| `redact` | `OMNI_REDACT` |
| `binary` (agent-scoped) | `OMNI_AGENTS__CLAUDE__BINARY` |
| `upstream` (agent-scoped) | `OMNI_AGENTS__CLAUDE__UPSTREAM` |
| `listen_port` (agent-scoped) | `OMNI_AGENTS__CODEX__LISTEN_PORT` |
| `chatgpt_routing` (agent-scoped) | `OMNI_AGENTS__CODEX__CHATGPT_ROUTING` |

A double underscore is the separator; a single underscore is part of a key's
own name, as in `LISTEN_PORT`.

## Scoping to one agent

Prefix `AGENTS__<NAME>__` to apply a setting to a single agent, exactly as
`[agents.<name>]` does in `omni.conf`:

```sh
OMNI_AGENTS__CLAUDE__MODE=off       # only affects `omni claude`
OMNI_AGENTS__CODEX__RECORD__ENABLED=false
```

The agent name is matched case-insensitively. A variable scoped to a
different agent than the one being launched is ignored — not a warning, just
not applicable.

## What the environment cannot set

The environment reaches only the keys above. `[native]`, `[sandbox]`, `[budget]`,
`[backends]`, `[models]`, `[mcp]` and the other tables can't be set this way. Nor can
`route`, an ordered list, or `env`, a map of your own keys:

```sh
OMNI_ROUTE__CLAUDE_OPUS_5=claude-sonnet-5     # does not work
```

```
omni: route.claude_opus_5: environment variable
  OMNI_ROUTE__CLAUDE_OPUS_5 does not map to a known config key
  "route.claude_opus_5" (route and env cannot be set via environment
  variables) ($OMNI_ROUTE__CLAUDE_OPUS_5)
```

Use `--model-map from=to` on the command line for a one-off rewrite — it
becomes a rule ahead of the configured ones — or a `[[route]]` list in a
config file for a durable one.

The same warning appears for any `OMNI_*` variable that does not name a real
key. A typo'd variable that silently did nothing would be worse: your config
would be inert and you would have no way to tell.

Some `OMNI_*` variables aren't settings and warn of nothing: `OMNI_HOME`,
`OMNI_EXPERIMENTAL`, the installer's (`OMNI_VERSION`, `OMNI_INSTALL_DIR`,
`OMNI_NO_INIT`, `OMNI_SKIP_CHECKSUM`, `OMNI_DOWNLOAD_BASE`, `OMNI_REPO`), those omni
sets for a session's commands, and a gateway's key (`OMNI_GATEWAY_<NAME>_KEY`).
`OMNI_EXPERIMENTAL=1` turns on commands that aren't part of the 1.0 release.

## OMNI_HOME

`OMNI_HOME` is not a config key — it relocates the entire tree that config
is read from:

```sh
OMNI_HOME=/tmp/omni-scratch omni init
OMNI_HOME=/tmp/omni-scratch omni claude
```

Everything moves with it: `omni.conf`, `credentials` and
`sessions/`. This is the supported way to keep omni's state somewhere other
than `~/.omni` — for a throwaway experiment, a second identity, or a test
harness that must not touch your real sessions. Note that the credentials
file moves too, so a relocated home starts with no stored keys.

Because it decides where config comes from, `OMNI_HOME` is never itself
treated as a config variable.

## Provenance

`omni config show` names the exact variable that set each value, so an
inherited setting from a shell profile or a CI environment is one command
away from being explained:

```
mode              "off"             $OMNI_MODE
record.enabled    true              $OMNI_RECORD__ENABLED
redact            true              ~/.omni/omni.conf:28
```
