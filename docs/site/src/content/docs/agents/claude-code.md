---
title: Claude Code
summary: How omni launches Claude Code, what it intercepts, and which
  features are available for it.
last_updated: 2026-11-19
related:
  - ../agents/codex/
  - ../interception/how-it-works/
  - ../configuration/configuration-file/
---

# Claude Code

Claude Code is the reference agent: it is the one whose wire format omni can
decode, and the one where every feature is available first.

```sh
omni claude
omni cc                # alias
omni claude-code       # alias
```

## Profile

| | |
|---|---|
| Names | `claude`, `claude-code`, `cc` |
| Binary | `claude`, resolved on `PATH` |
| Steering variable | `ANTHROPIC_BASE_URL` |
| Upstream | `https://api.anthropic.com` |
| Wire format | Anthropic Messages API |
| Model rewriting | supported (the only agent where it is) |
| All-traffic trust | `NODE_EXTRA_CA_CERTS` — Claude Code is a Node program |

`omni --help` reports whether the binary was found and where, so "is it
installed" and "which one will run" are answerable without a second command.

## Sandbox

omni turns on Claude Code's own sandbox for every launch, with
`--settings` on the command line, so that what Claude's Bash tool runs is
held to the same limits as its file tools:

- It can't read or write omni's run directory (`~/.omni/run`, where the
  session's writer socket is) or its identity directory (`~/.omni/identity`,
  where the device key and the key the daemon answers approvals with are).
- It can't write a folder the session has read-only.
- Its network goes only through Claude Code's own proxy, which asks before a
  new host. That is Claude Code's policy, not omni's: omni's egress policy
  applies to what goes through omni's proxy, and Bash's network doesn't.
- `failIfUnavailable` is on: on a machine where the sandbox can't start,
  Claude Code stops instead of running commands without it.
- `allowUnsandboxedCommands` is off: a command that fails in the sandbox
  isn't offered again outside it. The switches that would weaken it
  (`filesystem.disabled`, `network.allowAllUnixSockets`,
  `enableWeakerNestedSandbox`, `enableWeakerNetworkIsolation`,
  `allowNestedUserNamespaces`) are pinned off.

Claude Code itself, and the MCP servers it starts (omni's bridge and browser
among them), run outside the sandbox. Claude's own requests reach omni's proxy
as before.

Settings on the command line come before your user and project settings
files, so neither turns the sandbox off. You still can:

- your own `--settings` replaces omni's, sandbox and all;
- managed settings (`managed-settings.json` or a file in
  `managed-settings.d`) that set `sandbox.enabled` to false come before
  everything;
- `/sandbox` in the session may switch it.

Lists in Claude Code's settings merge from every file instead of the first
one winning, so omni can't pin them. A user, project or local settings file
can therefore open a way round the sandbox. It can list
`sandbox.excludedCommands`, which run outside it. Or it can allow a path that
reaches into omni's home, through `sandbox.filesystem.allowRead` or
`allowWrite`, `sandbox.network.allowUnixSockets`, or a `Read(...)` or
`Edit(...)` allow rule.

omni reads those files at launch, and says so for each of these cases. It
can't see `/sandbox`, and it can't read managed preferences pushed by MDM
(`/Library/Managed Preferences/com.anthropic.claudecode.plist`). For
`/sandbox` the launch notes what switching it off costs, and for the MDM
preferences it says they exist. With the sandbox off, Claude's commands can read
the key that lets omni's daemon answer this session's approvals. A question
only a person should answer then can't be kept from the agent.

## What gets intercepted

By default, requests to `https://api.anthropic.com` — every message
exchange, including streaming responses, captured as they cross the wire.
Anything else Claude Code talks to is untouched until
[all-traffic mode](../../interception/all-traffic/) lands.

Streaming is preserved exactly: each SSE event is flushed as it arrives, and
the response is recorded to a `.sse` file alongside the request that produced
it. The TUI must look the same through omni as without it.

## Pointing at a specific binary

If you have several installs — a released version and a local build, say —
pin one:

```toml
# ~/.omni/omni.conf
[agents.claude]
binary = "/Users/me/.local/bin/claude"
```

`omni --dry-run claude` prints the binary it resolved, so the pin is
verifiable before you launch anything.

## Pointing at a different upstream

`upstream` overrides where omni forwards to, which is what a gateway, a
regional endpoint, or a test server needs:

```toml
# ~/.omni/omni.conf
[agents.claude]
upstream = "https://my-gateway.internal"
```

This is a global or per-agent setting only. A project's `.omni.conf` may not
set it — a checkout that could redirect your API traffic is a checkout that
could exfiltrate your prompts. See
[Per-project config](../../configuration/per-project-config/).

## Extra environment

`[env]` injects variables into the child process:

```toml
# ~/.omni/omni.conf
[agents.claude.env]
ANTHROPIC_LOG = "debug"
```

omni's own steering variables always win over `[env]`. Pointing
`ANTHROPIC_BASE_URL` somewhere else from config would mean omni had launched
an agent it cannot see, which is never what you want; if you want omni out of
the way, use `--mode off` or run `claude` directly.
