---
title: Claude Code
summary: How omni launches Claude Code, what it intercepts, and which
  features are available for it.
last_updated: 2026-12-07
related:
  - ../agents/codex/
  - ../interception/how-it-works/
  - ../configuration/configuration-file/
---

# Claude Code

omni runs the Claude Code you already have, on your own sign-in.
`omni agents` shows whether it is installed and signed in.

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
| Model rewriting | supported ([model routing](../../interception/model-routing/)) |
| All-traffic trust | `NODE_EXTRA_CA_CERTS`, for the planned [all-traffic mode](../../interception/all-traffic/) |

`omni --help` reports whether the binary was found and where, so "is it
installed" and "which one will run" are answerable without a second command.

## Bridge, gate and browser

Every session gets omni's **bridge** by default, so it can message your other
sessions, and omni's **taint gate** in front of every tool: once the session has
read something untrusted, what would act on it waits for your yes
(`omni approve`). `--no-bridge` turns both off for one session.

While the bridge is on, web search is off, and omni won't start Claude Code with
permission checks skipped (`--dangerously-skip-permissions` or
`bypassPermissions`). See
[what protects a wrapped session](../wrapped-protection/).

`omni --browser claude` also lets it use [omni's browser](../../sessions/browser/),
signed out. It needs `"omni.browser"` in `native.first_party_servers`, the driver
from `omni setup browser`, and recording off.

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
  `network.allowLocalBinding`, `enableWeakerNestedSandbox`, `enableWeakerNetworkIsolation`,
  `allowNestedUserNamespaces`) are pinned off.

Claude Code itself runs outside the sandbox. So do the MCP servers it starts,
omni's bridge and browser among them, the commands its settings name (hooks,
the status line, helpers such as `apiKeyHelper`), and the hooks of skills and
agents. Claude's own requests reach omni's proxy as before.

Claude Code's own files are kept from the agent's commands and file tools:

- in the folder the session runs in, in each folder omni or you add with
  `--add-dir` (one flag can name several), and in the folder your
  `--project-config-root` names: what in `.claude` says what runs outside the sandbox
  (`settings.json`, `settings.local.json`, `skills`, `agents`, `commands`,
  `hooks`, `plugins`, `rules`, `output-styles`, `workflows`, `routines`,
  `scheduled_tasks.json`, `launch.json`, `loop.md`), and
  `.mcp.json`. The rest of `.claude` stays writable, as Claude Code keeps its
  worktrees in `.claude/worktrees`;
- your Claude Code directory (`~/.claude`, or `CLAUDE_CONFIG_DIR`, from your
  `[env]` too): all of it from commands, and from the file tools the same
  names plus `daemon.json`, `CLAUDE.md` and `jobs`, so Claude Code can still
  keep its plans and notes there;
- your `~/.claude.json`.

Each path is covered with links followed.

omni also denies the agent `EnterWorktree`. Entering a worktree loads that
worktree's own settings and skills, and Claude Code enters one under
`.claude/worktrees` without asking. That directory stays writable for the
worktrees Claude Code makes, so the agent could make one there and give it a
hook. Enter a worktree yourself, or start omni in it.

Those files say what runs outside the sandbox, and Claude Code reads them
again during a session, skills among them. If you want one changed, edit it
yourself. That has a few costs you will meet:

- Claude Code's preview flow asks the agent to create `.claude/launch.json`.
  It names commands that run outside the sandbox, so that is refused. Create
  it yourself.
- Asking the agent to update your own `CLAUDE.md` in `~/.claude`, or the
  `agent-memory` or `agent-memory-local` there, is refused too. Every session
  in every project loads `CLAUDE.md`, and every subagent of that type loads its
  agent memory. Edit them yourself. A project's own `CLAUDE.md` and its subagents'
  `agent-memory` and `agent-memory-local` are notes, not commands, and stay
  writable. With the bridge on, a tainted session's change to them waits for your
  yes, as its other edits and commands do.
- On Linux, a command can't create `.claude`, or `.claude/worktrees`, in a
  folder that has no `.claude`: Claude Code's sandbox keeps what is denied
  from being made there. Create `.claude` first.

Settings on the command line come before your user and project settings
files, so neither turns the sandbox off. You still can:

- your own `--settings` replaces omni's, sandbox and all;
- managed settings (`managed-settings.json` or a file in
  `managed-settings.d`) come before everything, and can turn it off or set
  back any switch omni pins;
- `/sandbox` in the session may switch it.

Lists in Claude Code's settings merge from every file instead of the first
one winning, so omni can't pin them. A user, project or local settings file
can therefore open a way round the sandbox:

- commands that run outside it:
  - `sandbox.excludedCommands`;
  - `hooks`;
  - `statusLine`, `subagentStatusLine` and `fileSuggestion` commands;
  - `apiKeyHelper`, `proxyAuthHelper`, `awsAuthRefresh`, `awsCredentialExport`,
    `gcpAuthRefresh` and `otelHeadersHelper`;
  - `processWrapper`;
  - plugins (`enabledPlugins`, `extraKnownMarketplaces`);
  - any other key whose value is a `command`, or whose name ends in
    `Helper`, `AuthRefresh` or `Export`;
- MCP servers: yours and this project's in `~/.claude.json`, and a project's
  `.mcp.json` servers once they are on;
- skills, agents and commands whose front matter has hooks: yours, and each
  project folder's and those above it up to its repository, agents and
  commands in subfolders too, hidden ones and through links, as Claude Code
  finds them. A folder omni can't read is said. omni reads only plain `key:` lines in front
  matter, and says when a file's front matter is written some other way (a
  flow mapping, a quoted or explicit key, a merge), as it can't tell. It
  reads up to 2,000 in each `.claude`, and says so when there are more;
- in any settings file's `env`, a variable that makes what runs outside the
  sandbox load code from elsewhere (`NODE_OPTIONS`, `PATH`, `ZDOTDIR`,
  `BASH_ENV`, `PYTHONPATH`, `DYLD_*`, `LD_*` and the like);
- your own `--plugin-dir`, `--plugin-dir-no-mcp`, `--plugin-url`,
  `--mcp-config` or `--agents`;
- a folder of the session's, omni's home or your Claude Code directory with
  `[`, `]`, `?`, `*`, `{`, `}` or `\` in its path, which Claude Code reads as a
  pattern, so omni's denies there may not match;
- a path that reaches into omni's home, through
  `sandbox.filesystem.allowRead` or `allowWrite`,
  `sandbox.network.allowUnixSockets`, or a `Read(...)` or `Edit(...)` allow
  rule. omni reads the path relative to the settings file and to where the
  session runs, and follows links;
- this machine in `sandbox.network.allowedDomains`: `localhost`, `127.0.0.1`,
  `::1` or any other loopback spelling, with or without a port, or a wildcard
  that could match one. omni's gate and model proxy listen there.
- `sandbox.network.httpProxyPort` or `socksProxyPort`: your own proxy takes
  the place of Claude Code's, so `allowedDomains` no longer decides where
  commands go, and they can connect to that port on this machine.

omni reads those files by exact key, as Claude Code does. A file it can't
read, one that isn't valid JSON or a pipe in a file's place, is reported too.
It reads them as the launch starts, and says what it finds. That isn't every
way round the sandbox:

- omni doesn't see what changes in the files later in the session;
- Claude Code also loads skills from `.claude` directories deeper in the
  folder it runs in, as the session reaches them, and runs their hooks
  outside the sandbox. The agent could make one in a folder it may write,
  such as `src/.claude/skills/x/SKILL.md`.
  - On every system, omni denies Claude's file tools any `.claude` below each
    project folder's own (`Edit(//<folder>/*/**/.claude/**)`), so that holds
    even in `bypassPermissions`. The cost: in a monorepo, Claude can't edit
    `packages/x/.claude/…` (its `CLAUDE.md`, its settings) for you, even when
    `packages/x` is a folder of its own in the session.
  - The one `.claude` left out is the folder Claude runs in: its own, and,
    when it is a worktree under a `.claude`, its files. A session folder
    above it gets a deny for each entry beside the way down to it instead of
    one glob, so its other folders stay covered. An entry made there after
    the launch isn't covered. Where omni can't list a folder on the way down,
    it keeps the one glob, and says that Claude can't change its own
    `.claude` then.
  - On macOS, omni also denies its commands writes to any `.claude` below each project folder's
    own (a glob, `<folder>/*/**/.claude`, which Claude Code's sandbox enforces
    there). But a folder made somewhere else the sandbox lets it write, and
    moved in whole with one rename or linked in with a symlink, still lands.
    The cost: its commands can't write files in such a `.claude` either, so
    a `git checkout` or `git pull` that changes a tracked file under
    `packages/x/.claude` or in a worktree's `.claude` fails. Run it yourself.
  - On Linux, Claude Code's sandbox drops glob write denies, so nothing stops
    its commands.

  To close this yourself, set `"disableAllHooks": true` in your Claude Code
  settings. That turns off your own hooks too, which is why omni doesn't set
  it;
- it can't see `/sandbox` switching the sandbox off;
- it can't read managed preferences pushed by MDM, the system's or yours
  (`/Library/Managed Preferences/…/com.anthropic.claudecode.plist`).

The launch says what each of those would cost, and that MDM preferences are
there when they are. With the sandbox off, Claude's commands can read
the key that lets omni's daemon answer this session's approvals. A question
only a person should answer then can't be kept from the agent.

## What gets intercepted

By default, requests to `https://api.anthropic.com` — every message
exchange, including streaming responses, captured as they cross the wire.
The proxy doesn't touch anything else Claude Code talks to;
[all-traffic mode](../../interception/all-traffic/) is not built yet.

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
the way, run `claude` directly.
