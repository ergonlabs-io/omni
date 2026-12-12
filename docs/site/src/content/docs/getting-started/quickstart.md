---
title: Quickstart
summary: A first session end to end — initialize the home directory, run an
  agent through the proxy, and read what was recorded.
last_updated: 2026-12-07
related:
  - ../getting-started/installation/
  - ../sessions/recorded-sessions/
  - ../reference/cli/
---

# Quickstart

This is a first session from the command line, with Claude Code or Codex. For a first
task in the desktop app, see [Your first task](../first-task/).

This assumes omni is installed and at least one agent (`claude` or `codex`)
is on your `PATH`. See [Installation](../installation/) otherwise.

## 1. Initialize

```sh
omni init
```

Creates `~/.omni` with a fully commented `omni.conf` and an empty
`sessions/`, and starts the omni daemon. It is idempotent and never overwrites a file you
have edited, so run it again any time you want a missing piece restored.

```sh
omni config path      # where omni thinks its home is
omni --help           # which agents were found on PATH
```

## 2. Look before you launch

`--dry-run` prints the resolved binary, what omni would add to the launch, and
the effective config values with the layer that set each. It launches no agent
and binds no proxy.

```sh
omni --dry-run claude
```

```
would launch: /Users/me/.local/bin/claude
sandbox args: [--settings={...}] (before yours; the session's folders are added at launch)
sandbox: omni turned on Claude Code's sandbox: ...
with env:
  ANTHROPIC_BASE_URL=http://127.0.0.1:<ephemeral>
config:
  mode                   "record"                 ~/.omni/omni.conf:21
  record.enabled         false                    ~/.omni/omni.conf:28
  redact                 true                     ~/.omni/omni.conf:33
  ...
bridge: on, on by default; turn it off for one run with --no-bridge; ...
browser: off — turn omni's browser on for one run with --browser
recording: off — enable with --record, or record.enabled in config
```

:::note[Changing a value]
The keys `omni init` writes under `[agents.<name>]` are commented out, and
recording is off until you ask for it. Uncomment a key under `[agents.claude]` to override a
global default for `omni claude` only, and `--dry-run` to confirm what is
actually in effect, including which line set it. The commented
`[[agents.claude.route]]` block is
[model routing](../../interception/model-routing/).
:::

The `with env` block is how model traffic reaches omni: one base-URL variable,
scoped to this child process. The sandbox and bridge lines are flags on the
agent's command line. Nothing is installed, and your agent's own settings files
are not changed.

## 3. Run a session

```sh
omni claude
```

Claude Code starts with its usual TUI, keys and resize behavior, because it runs
in a PTY that omni passes through byte for byte. Before it takes the screen, omni
prints a few notes about the sandbox it turned on.

Two things differ from running `claude` yourself. The
[bridge and taint gate](../../agents/wrapped-protection/) are on, so web search is
off, and once the session has read something untrusted, such as a web page, it
waits for your yes before acting. Answer from another terminal with
`omni approve`. `omni --no-bridge claude` starts a session without them.

Everything after the agent name is the agent's:

```sh
omni claude --resume            # --resume goes to Claude Code
omni --record claude            # --record is omni's
```

Add `-v` to see more of omni's diagnostics (the proxy address, the session
directory) on stderr.

## 4. Record a session and read it

Nothing was written to disk in step 3: recording is off until you ask for it.
Run it again with `--record`, then look at what it left behind.

```sh
omni --record claude
```

```sh
ls ~/.omni/sessions
# 2026-12-07T09-14-02-claude

cd ~/.omni/sessions/2026-12-07T09-14-02-claude
cat recording.json
```

```json
{
  "format": 1,
  "agent": "claude",
  "omni_version": "1.0.0",
  "redacted": true,
  "start_time": "2026-12-07T09:14:02Z",
  "end_time": "2026-12-07T09:31:48Z",
  "exchanges": 27,
  "summary": {
    "input_tokens_total": 41233,
    "output_tokens_total": 8890,
    "cache_creation_input_tokens_total": 21044,
    "cache_read_input_tokens_total": 388102
  }
}
```

Bodies are kept verbatim; everything about an exchange lives in one
append-only index:

```
exchanges.jsonl             headers, status, and timing — two lines per exchange
001.response.sse            the response body — .sse when streaming, .json otherwise
requests/main.delta         the request bodies, as deltas between turns
```

```sh
# what did the upstream actually return?
jq -r 'select(.type == "response") | "\(.seq) \(.status) \(.ttfb_ms)ms"' exchanges.jsonl
```

`cache_read_input_tokens_total` is the number to watch. It is the direct
measure of whether the provider's prompt cache is still being hit; a session
where it collapses is a session that got more expensive. See
[Recorded sessions](../../sessions/recorded-sessions/).

## 5. Turn it off

Recording is already off unless you pass `--record`, so the way to stop
writing a session is to leave the flag out. To make it the default for one
agent instead, set `record.enabled = true` under `[agents.claude]` in
`~/.omni/omni.conf`, and `--no-record` will still turn it off for a single
run.

To only forward model traffic, with no routing and no recording:

```sh
omni --mode off claude
```

The bridge and gate are separate: `--no-bridge` turns those off. To take omni out
of the path entirely, run `claude` itself.

See [Configuration file](../../configuration/configuration-file/).

## Where to go next

- [Native sessions](../../sessions/native-sessions/) — omni's own agent, on your
  API key.
- [How interception works](../../interception/how-it-works/) — what sits
  between the agent and the API, and what it is allowed to do.
- [Recorded sessions](../../sessions/recorded-sessions/) — the on-disk
  format in full.
- [CLI reference](../../reference/cli/) — every flag, subcommand, and exit
  code.
