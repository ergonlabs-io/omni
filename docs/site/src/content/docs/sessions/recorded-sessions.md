---
title: Recorded sessions
summary: The on-disk format of a recorded session, what recording.json summarizes,
  and how recording stays out of the way of the traffic it captures.
last_updated: 2026-12-07
related:
  - ../sessions/redaction/
  - ../interception/how-it-works/
  - ../configuration/configuration-file/
---

# Recorded sessions

This page is about recording the model traffic of Claude Code and Codex. For
Codex, [its model calls have to reach omni](../../agents/codex/) first. A
[native session](../native-sessions/) always keeps its own log.

Recording is **off by default**. Turn it on for one run with `--record`, or
make it your default in `~/.omni/omni.conf`:

```bash
omni --record claude
```

```toml
[defaults]
record.enabled = true
```

It is off by default because a recording holds the prompts your agent sent,
and those routinely carry source code and secrets out of your working
directory. Interception and routing leave no trace of your traffic; recording
is the part that writes your work to disk, so it is the part you opt into.

With recording off, a running session still has a small directory here, so that
the daemon can list and reach it. It says which agent is running and in which
folders, and nothing of its model traffic. It is removed when the agent exits,
unless something was added to it during the run, such as a message from another
session, an approval, or a folder granted through a client. A session that was killed leaves its directory behind.

Every recorded session writes one directory under `~/.omni/sessions`, named
for when it started and which agent ran:

```
~/.omni/sessions/2026-12-07T09-14-02-claude/
├── recording.json
├── exchanges.jsonl
├── usage.jsonl
├── 001.response.sse
├── 002.response.sse
├── ...
├── requests/main.delta
├── log/
└── meta.json
```

Two sessions started in the same second get a numeric suffix rather than
sharing a directory.

## Bodies stay verbatim; everything else is one index

Exchanges are numbered in the order the proxy saw them.

| File | Contents |
|---|---|
| `exchanges.jsonl` | One JSON object per line: headers, status, timing, for every exchange. |
| `usage.jsonl` | One JSON object per line: token counts, model and latency, for every model call. |
| `NNN.response.sse` or `.json` | The response body. `.sse` when the response was a stream, `.json` otherwise. |
| `requests/<thread>.delta` | The request bodies of one thread, as deltas. |
| `log/`, `meta.json` | The session log, with one `model_call` item per call that refers to these bodies. |

Bodies are stored verbatim, not reformatted. What is on disk is what crossed
the wire, which is the only version worth keeping — a prettified copy answers a
different question than the one you will be asking, and a body escaped into a
JSON string is one neither `jq`, `git diff`, nor you can read.

Every request repeats the whole conversation, so storing each one whole would
make a session's size grow with the square of its length. Each request is
instead stored as the bytes that differ from an earlier request in the same
thread, and omni rebuilds it byte for byte. Requests that aren't part of a
conversation go in `side.delta` and `other.delta`.

`cat` can't read a delta file, so `omni session request` prints a request for
you. It takes a session (a directory name under `~/.omni/sessions`, the start of
one, or a path) and an exchange number, and writes the body to stdout exactly as
it crossed the wire:

```bash
omni session request 2026-12-07T09-14-02-claude 12 | jq .model
```

It reads files and doesn't need the daemon. It works the same on a recording
from before deltas, where each request is an `NNN.request.json` file.

The extension is chosen from the response's `Content-Type`, so streaming and
non-streaming responses are distinguishable without opening them.

## exchanges.jsonl

Two lines per exchange — a `request` line and a `response` line — each
appended as soon as its headers are known, so a session killed mid-stream
still leaves an accurate index of everything that completed.

```json
{"seq":1,"type":"request","time":"2026-12-07T09:14:02.118Z","method":"POST","url":"/v1/messages","header":{"X-Api-Key":["[REDACTED]"]},"body_ref":"requests/main.delta#1:1a2b3c4d"}
{"seq":1,"type":"response","time":"2026-12-07T09:14:03.402Z","status":200,"ttfb_ms":1284,"header":{"Content-Type":["text/event-stream"]},"body_file":"001.response.sse"}
```

`body_file` names the sibling file holding a response, and `body_ref` the
record holding a request. Both are relative, so the index stays valid after
the directory is moved or committed to a corpus. `ttfb_ms` is
measured from the request line, so for a streamed response it is
time-to-first-byte rather than total duration.

Because it is one line per event, ordinary tools answer most questions
without a script:

```bash
# every non-200 in this session
jq 'select(.type == "response" and .status != 200)' exchanges.jsonl

# slowest responses first
jq -r 'select(.type == "response") | "\(.ttfb_ms)ms \(.seq)"' exchanges.jsonl | sort -rn | head
```

## recording.json

```json
{
  "format": 1,
  "agent": "claude",
  "omni_version": "1.0.0",
  "redacted": true,
  "start_time": "2026-12-07T09:14:02.114Z",
  "end_time": "2026-12-07T09:31:48.007Z",
  "exchanges": 27,
  "summary": {
    "input_tokens_total": 41233,
    "output_tokens_total": 8890,
    "cache_creation_input_tokens_total": 21044,
    "cache_read_input_tokens_total": 388102
  }
}
```

`format` is the recording's format, which its `exchanges.jsonl` and
`usage.jsonl` rows are in too. An omni older than the recording refuses to read
it, and says so. See [On-disk formats](../../reference/on-disk-formats/).

`redacted` records whether [credential redaction](../redaction/) was on for this
capture, so a session's provenance travels with it — you never have to remember which
setting was in effect when it was made. An `agent_version` field is reserved
for the agent's own version string and is omitted until omni learns it.

An initial `recording.json` is written when the session starts and finalized
on exit, so a session that ends in a crash still leaves a readable, if
incomplete, record.

Recordings made by older versions keep this summary in `meta.json` and each
request in an `NNN.request.json` file. omni still reads them.

### The numbers that matter

Token totals are parsed out of response bodies as they stream past, for both
SSE and non-streaming responses.

`cache_read_input_tokens_total` is the one to watch. Providers cache prompt
prefixes, and cache reads are dramatically cheaper than fresh input. In a
long session, cache reads should dominate. When that number collapses,
something is changing the request prefix between turns, and the session is
costing more than it should — which is precisely the failure a tool that sits
in the middle of your requests could introduce. Recording it unconditionally
means the before-and-after comparison is always available.

## Recording never gets in the way

The recorder runs beside the exchange, never in front of it:

- Response bytes go to the client **first**, then to the recorder.
- Writing happens on a background goroutine behind a buffered channel.
- If the disk cannot keep up, frames are dropped from the capture — with a
  warning — rather than applying backpressure to the response.
- If the recorder cannot be created at all, the session runs without
  recording and says so on stderr.

The rule is that a recording problem is never your outage. A capture with a
gap in it is a bad outcome; a session that stalls because a log file could
not be written is a much worse one.

## Turning it off

```sh
omni --mode off claude              # this run only
```

```toml
# ~/.omni/omni.conf
[defaults]
mode = "off"
```

`mode = "off"` disables recording for the session; the proxy still runs and
still forwards. Per-agent and per-project overrides work the same way — see
[Configuration file](../../configuration/configuration-file/).

## How long sessions are kept

omni deletes a session, recording included, once nothing has touched it for 90
days. `sessions.retention_days` in `omni.conf` changes that, and 0 turns it off.
`omni session gc` lists what would go, and `omni session delete <session> --yes`
removes one now. While recording, bodies are always captured.

## What a session contains

A recorded session holds your prompts, the model's replies, and whatever
source code, file contents, and command output the agent sent along with
them. Credentials are redacted from headers and query strings, and login
exchanges keep their bodies off disk; nothing else about the content is
filtered.

Directories are created `0700` and files `0600` — readable by you and not by
other users on the machine. Treat the directory with the same care you would
treat the repository it came from, and see [Redaction](../redaction/) for
exactly what is and is not scrubbed.
