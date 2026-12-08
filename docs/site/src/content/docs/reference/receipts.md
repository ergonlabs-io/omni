---
title: Receipts and limits
summary: See what sessions cost with omni report, and stop runaway ones with
  caps and circuit breakers.
last_updated: 2026-12-07
related:
  - ../report/
  - ../../configuration/configuration-file/
---

# Receipts and limits

## What it cost

```sh
omni report
```

shows the last 7 days: dollars, tokens, how much came from the prompt cache, and what
missed it, ranked by the extra cost.

```sh
omni report --since 24h
omni report --session <id>
omni report --by project
```

Native sessions are always counted. A Claude Code or Codex run is counted only if it was
recorded (`omni --record claude`). Without that it shows as unknown, never as free.

Dollars are list prices built into your version of omni, so a subscription or a
negotiated rate will differ. How to read the output is in
[Model cost reports](../report/).

## Spending caps

There is no cap unless you set one. The quickest:

```sh
omni key cap 10
```

caps every session at $10 a day. For per-session caps, add `[budget]` to
`~/.omni/omni.conf`:

```toml
[budget]
session_max_dollars = 5.0
day_max_dollars     = 25.0
session_max_minutes = 120   # one run of claude or codex
```

## Circuit breakers

A breaker stops a session at a cap, or when Claude Code or Codex sends the same request
over and over, which is always checked. Nothing it did is lost.

```sh
omni breaker
```

lists what is stopped. Only you can let one go on, from a terminal:

```sh
omni breaker clear <session> --allow 5
```

The number is in the cap's unit: dollars, tokens, minutes or repeats. Every key and the
details are in
[Budgets and circuit breakers](../../configuration/configuration-file/#budgets-and-circuit-breakers).
