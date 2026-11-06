---
title: CLI reference
summary: omni's flags, subcommands, argument-passthrough rule, and exit
  codes, verified against the argument parser.
last_updated: 2026-08-31
related:
  - ../getting-started/installation/
  - ../configuration/configuration-file/
---

# CLI reference

```
omni [flags] <agent> [agent-args...]
omni <subcommand> [flags]
```

Run `omni --help` for the authoritative list; it also reports which agents
were found on your `PATH`.

## The passthrough rule

Everything after the agent name belongs to the agent, verbatim. omni's own
flags come before it. `--` is accepted as an explicit terminator.

```sh
omni --mode record claude --some-claude-flag  # --mode is omni's, the rest is Claude's
omni claude --help                            # Claude Code's help
omni --help                                   # omni's help
```

An unknown flag before the agent name is an error rather than a
pass-through — a tool that silently swallows the agent's arguments is worse
than one that stops.

Reserved names always resolve as subcommands and can never be agents. If a
name is ambiguous, `omni run <agent>` is the unambiguous form.

## Flags

| Flag | Value | Meaning |
|---|---|---|
| `--mode` | `off\|record` | Interception mode. Overrides config. |
| `--record` | | Record this session to `~/.omni/sessions`. Off by default. |
| `--no-record` | | Force recording off for this run. Wins over `--record`. |
| `--record-only` | | Shorthand for `--mode record --record`. |
| `--browser` | | Let a Claude Code or Codex session drive omni's browser for this launch, beside its own browser tools. What pages show reaches the agent's provider as tool results, under your own plan. Steps that need you are asked in omni, never in the agent. See [the browser in Claude Code and Codex](../../sessions/mcp-servers/#the-browser-in-claude-code-and-codex). |
| `--model-map` | `from=to` | One-off model rewrite. Repeatable. |
| `--all-traffic` | | Full MITM of all traffic, not just the LLM API. Requires a CA, and fails loudly on agents with no confirmed trust mechanism. |
| `--dry-run` | | Print what would happen; launch nothing. |
| `-v`, `--verbose` | | Diagnostics to stderr: the proxy address, each applied route, and any routed request a backend answered with an error. Repeatable. |
| `--version` | | Version, commit, and build date. |
| `-h`, `--help` | | omni's help. |

`--model-map` on an agent whose wire format omni cannot decode is an error
naming the limitation. Model rewriting is Anthropic-only in this version;
other agents are forwarded (and recorded, if you asked for it) but not
rewritten.

Recording is off unless `--record` or `record.enabled` turns it on, and it
additionally needs a mode that intercepts at all — `--mode off --record`
records nothing, because there is no tee to record from. `--dry-run` says
which of the two is stopping it.

## Subcommands

| Subcommand | What it does |
|---|---|
| `init` | Create or repair `~/.omni`. Idempotent; never overwrites an existing file. |
| `config path` | Print the home directory. |
| `config show [--agent X]` | Effective configuration, annotated with the layer that set each value. |
| `config check [--agent X]` | Validate configuration and exit. Binds nothing, launches nothing. |
| `run <agent>` | Run an agent — the unambiguous form of `omni <agent>`. |
| `serve` | Run the omni daemon in the foreground, until `SIGTERM` or ctrl-C. There is one per machine; `init` and `config` start it in the background if it isn't running. Agents don't need it. |
| `serve --install` | Write a launchd agent (macOS) or systemd user unit (Linux), and print the command that loads it. |
| `ca` | Manage the Tier 2 certificate authority. Not yet implemented. |
| `sessions` | List the daemon's sessions with their addresses. `sessions rename <session> <name>` renames one, and its old name and address keep working. `sessions compact <session>` has a native session replace what it has so far with a summary, at its next step if it's busy, and waits for that. `sessions delete <session> --yes` removes it and the sessions below it for good, and its address answers "gone" from then on. A session whose writer has stopped answering shows its PID under STUCK, and `sessions kill-writer <session>` ends that process after asking (`--yes` skips the question). The agent in that terminal dies with it. `sessions request <session> <exchange>` prints a recorded request exactly as it was sent, to stdout. `sessions gc --yes` removes the sessions nothing has written to for longer than `sessions.retention_days` (90 days by default), with old checkpoints and stored content nothing refers to, and browser captures older than `sessions.capture_retention_days`; without `--yes` it lists them. The daemon does the same on its own at start and every hour, unless `sessions.retention_days` is 0; then gc needs `--older-than`. `sessions scrub <session> --yes` reads a secret from stdin and removes it from everything omni keeps of the session: each log entry that holds it keeps its place and a hash and loses its content, recorded bodies and task output that hold it go, and so do the session's checkpoints. See [Recorded sessions](../../sessions/recorded-sessions/). |
| `sessions` | List the daemon's sessions with their addresses. `sessions rename <session> <name>` renames one, and its old name and address keep working. `sessions delete <session> --yes` removes it and the sessions below it for good, and its address answers "gone" from then on. |
| `revert <session>` | Undo what a native session did to your files: its latest turn, or with `--to <turn>` everything after that turn. Only what the session changed goes back. If something else changed a file the session did too, it stops before changing anything and lists them, and `--force` goes ahead, keeping a copy. `--dry-run` says what would happen, and `--list` shows the checkpoints. Secrets such as `.env`, what `.gitignore` names, `node_modules` and files over 16 MiB aren't kept, so they can't be put back, and it says if one changed. Exits 1 if it stopped at a conflict. |
| `report [--since <duration> \| --session <id>] [--json]` | Model costs, token counts, cache hit rates and miss causes ranked by extra dollars. Defaults to calls in the last 7 days. See [Model cost reports](../report/). Report usage errors exit 2. |
| `todo <session>` | Show a native session's todo list: where each step has got to, the background task it links to and what the model calls made while it was in progress have cost. It says when a list has work left and hasn't changed in a while. `--json` prints what the daemon sent. |
| `mcp` | Credentials for MCP servers: `login`, `token`, `secret`, `list`, `logout`, `unset`. See [MCP servers](../../sessions/mcp-servers/#credentials). |
| `gateway` | Connect omni's own sessions to an inference gateway: `add`, `change`, `key`, `certs`, `test`, `use`, `remove`. The key is asked for or read from stdin, and never an argument. `certs` gives a gateway its own CA bundle or client certificate. See [Inference gateways](../../configuration/gateways/). |
| `key` | Your own API keys for native sessions: `add <provider>`, `enable`, `disable`, `remove`, and `cap <dollars>` for a daily spend cap. `add` asks for the key at a terminal without showing it, never takes it as an argument or from a pipe, and keeps it in your OS keychain. A key covers the projects you enable it for. See [Your own API key](../../configuration/credentials/#your-own-api-key-for-native-sessions). |
| `device [<person-device>]` | Show this device's name, or set it, once. It's the first part of every session's address, like `priya-mac/shop-api/backend-orders`. |
| `approve [<id>]` | List what sessions are waiting on, or answer one: yes, once, unless `--reject` or `--always` says otherwise. See [Permissions](../../configuration/permissions/). |
| `stop <session>` | Stop what a session and the sessions it started are doing, without asking its model: a step under way is cut off, a question waiting is answered no, and the project's browser stops loading and forgets every step it was asked to take. The session stays. See [Permissions](../../configuration/permissions/#stopping-and-what-happened). |
| `breaker` | List the sessions a circuit breaker stopped: the cap, its limit, what was reached, and since when. |
| `breaker clear <session> --allow <n>` or `--limit <n>` | Let a session a breaker stopped go on, with a one-off allowance on top of its limit or a new limit for the rest of the session, in the cap's unit. `--cap` names another cap than the one it tripped on. It needs a terminal, and the session's log records who cleared it. See [Budgets and circuit breakers](../../configuration/configuration-file/#budgets-and-circuit-breakers). |
| `activity <session>` | What a session's browser steps did, and those of the sessions it started, one line each in plain words. `--json` prints the log's entries. |
| `ask <session> "<question>"` | Put a question to a native session on this device, and print its answer and nothing else. `--timeout` says how long to wait, 10 minutes unless you say. Exits 75 if no answer comes in time. The question stays with the session, and `omni attach` shows what it says later. |
| `inbox` | List the messages sessions have received and not read yet, and say how many approvals are waiting. Omni vouches for who sent each one and how they stand to the session, and anything after `they say` is the sender's. `--session` narrows it to one session, and `--json` prints what the daemon sent. |
| `schedule` | Run a prompt later in a native session: once with `--at` or `--in`, or again and again with `--cron`. `list`, `create`, `pause`, `resume`, `extend` and `delete`. A schedule fires only while the daemon is running on an awake machine, and a daemon restart holds every one, so that it runs nothing until you `resume` it. A recurring schedule ends after 7 days unless `--expires` says otherwise, and pauses itself at a spending limit or after 3 failures in a row. With `--check` it is a watch: a command runs at each time in the session's sandbox, with no model call, and the prompt only goes in when `--wake` says, by default when its exit code or output changes. A tainted session's watch stops. |
| `completions` | Generate shell completions. Not yet implemented. |
| `version`, `help` | Same as `--version` and `--help`. |

## Exit codes

**When the agent ran, omni exits with the agent's exit code.** A script
wrapping `omni claude` sees exactly what bare `claude` would give it.

When omni itself fails before or instead of the agent, it uses `sysexits.h`
codes, which are unlikely to collide with an agent's own:

| Code | Name | Cause |
|---|---|---|
| `2` | Report usage | Bad arguments to `omni report`. |
| `64` | `EX_USAGE` | Bad flags, unknown agent, malformed invocation for other commands. |
| `66` | `EX_NOINPUT` | A referenced config file is unreadable. |
| `69` | `EX_UNAVAILABLE` | Agent binary not on `PATH`, the proxy could not bind, or a daemon is already running. |
| `70` | `EX_SOFTWARE` | Internal error — a bug in omni. |
| `75` | `EX_TEMPFAIL` | `omni ask` didn't get an answer in time. |
| `78` | `EX_CONFIG` | Configuration invalid, syntactically or semantically. |

Collisions are still possible in principle. The disambiguator is that every
omni-originated failure prints to stderr prefixed `omni: `, and the agent's
output never is.

## Output discipline

omni writes nothing to stdout that the agent did not write. Diagnostics,
warnings, and errors go to stderr; there is no banner. `omni <agent>
2>/dev/null` gives you byte-identical stdout to running the agent directly.

That holds on both sides of the process. The launcher copies PTY bytes
through without interpreting them, and the proxy's tests assert that request
and response bodies arrive byte-identical, streaming frames included. If you
see something on stdout that the agent did not print, that is a bug worth
reporting.

Next: [Configuration schema](../config-schema/) for every key the flags
override, or [Troubleshooting](../troubleshooting/) when an invocation does
something you did not ask for.
