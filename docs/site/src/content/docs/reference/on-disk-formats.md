---
title: On-disk formats
summary: How each file omni keeps says which omni wrote it, and what an older or
  newer omni does with it.
last_updated: 2026-12-07
related:
  - ../config-schema/
  - ../protocol/
  - ../../sessions/recorded-sessions/
---

# On-disk formats

Everything omni keeps under its home (`~/.omni`, or `$OMNI_HOME`) names the
format it is in. An omni reads its own format and every older one. It refuses a
newer one with a sentence that says to update omni, and doesn't change it, so
going back a release never damages what the newer release wrote.

A format number goes up only for a change an older omni would read wrongly: a
field removed, renamed or given another type, or a file moved. A new optional
field doesn't need one. Readers skip fields they don't know.

| What | Where its number is | This release |
|---|---|---|
| The home's layout | `home.json`: `{"layout": 1}` | 1 |
| A session | the session's `meta.json`: `"format"` | 1 |
| A recording | its `recording.json`: `"format"` | 1 |
| Schedules | `schedules.json`: `"version"` | 1 |
| `omni.conf` | a top-level `schema = 1` | 1 |

A file from before its number was written is format 1.

## The home

`omni init` writes `home.json`, and the daemon checks it each time it starts.
A home with no `home.json` is marked as layout 1. A home a newer omni laid out
stops the daemon and `omni init` before either writes anything. The layout
covers which files are where, and the formats of the files that don't name their
own.

## Sessions

A session is a directory under `sessions/`: `meta.json`, and its log in `log/`.
A session in a newer format isn't listed, and opening, reading or following it
fails with the error code `newer_format`. The daemon's log says once which
session it left out.

The log is JSON Lines, one entry a line, each entry in this order:

```json
{"seq":1,"sessionId":"…","epoch":1,"turnId":"…","emittedAtMs":1764000000000,"item":{"id":"…","kind":"…","v":1,…}}
```

`turnId` is left out when an entry has no turn. The order is part of the
format: omni reads `seq` from the front of each line and takes the rest apart in
this order without a full parse. An item starts with `id`, `kind` and `v`.

Items never make a session unreadable. One of a kind this omni doesn't know, or
one of a kind it knows that doesn't decode, is kept as written and shown as an
item it can't read. Every other entry still reads. An item's `v` is the item
version that wrote it. omni goes by the item's kind, never refuses an item for
its `v`, and ignores fields it doesn't know.

## Recordings

A recording's `recording.json` is written when it starts, so its `format`
comes before any row. The rows of `exchanges.jsonl` and `usage.jsonl` are in
the recording's format and don't repeat it. A newer recording is refused by
`omni report` and by replay.

## omni.conf

See [`schema`](../config-schema/#schema). A file for a newer schema has the
settings this omni doesn't know ignored with a warning, not refused.
