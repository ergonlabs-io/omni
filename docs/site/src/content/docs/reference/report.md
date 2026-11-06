---
title: Model cost reports
summary: Report model costs, token usage, cache hits and the cost of cache misses.
last_updated: 2026-11-05
related:
  - ../cli/
  - ../../sessions/recorded-sessions/
---

# omni report

```sh
omni report
omni report --since 24h
omni report --since 30m --json
omni report --session <id>
```

`omni report` reads this device's local sessions without starting the daemon or
changing any session files. It includes recorded wrapped agents (with the agent
named) and native sessions (`omni`). Older recordings also work. Wrapped calls
without recordings cannot be recovered: they produce a warning and an unknown
cost, never a free session.

| Flag | Meaning |
|---|---|
| `--since <duration>` | Calls sent in the last duration, default `7d`. Accepts positive Go durations such as `24h`, `30m` and `1h30m`, or whole days such as `7d`. A day is exactly 24 hours. |
| `--session <id>` | All calls of one session, regardless of the default window. Accepts a directory ID or an unambiguous ID prefix. Cannot be combined with `--since`. |
| `--json` | One versioned JSON object on stdout. Warnings are inside the object. |
| `--help`, `-h` | Show help. |

Both value flags also accept `--flag=value`. Duplicate value flags, nonpositive
or overflowing durations, unknown arguments and ambiguous IDs are usage errors.
A window includes calls at either endpoint. Future calls are excluded. Cache
attribution uses the complete session history before filtering, so a call near
the window's beginning can still explain a miss against its predecessor.

## Reading the output

The total comes first, followed by sessions in descending known dollar cost;
unpriced sessions sort last. Equal costs sort by session ID. Headings keep long
IDs outside the aligned numeric columns so the table fits an 80-column terminal.
Large token counts use scientific notation; JSON retains exact counts.

`INPUT`, `WRITE`, `READ` and `OUTPUT` are disjoint token billing classes. Input is
uncached input; the cache hit rate is:

```text
cache reads / (uncached input + cache writes + cache reads)
```

These are token-weighted rates, including in the total. Unknown input usage or
an empty denominator produces `-`, not a made-up rate. Token totals are observed
counts. The report says when some counts are missing. Cache writes use the
reported total or the sum of lifetime splits, whichever is larger, without
counting the splits twice. An absent optional cache-write count contributes no
observed writes, as in the ledger.

Dollars use the ledger's prices at the date each call was sent, including cache
write lifetimes, tier, long-context thresholds and geography. They are actual
usage at list rates; subscription charges or negotiated prices can differ.
`+` after a dollar amount means it is a known floor: some usage is partial or
unpriced. A completely unpriced session says `unpriced`, with each unknown
model's tokens. A mixed total includes only known dollars and keeps unpriced
usage visible separately. Failed calls with no usage are not billed.

Up to three miss causes appear beneath each total/session, ranked by extra
known dollars, with all causes available in JSON. Extra dollars are a miss's
actual cost minus the cost of the same call if all its input were cache reads;
output stays the same. No second set of prices is used. `first` is an
informational first call, `ttl_gap` a gap past the cache lifetime, `queued` a
queue delay past it, `model_changed` a different model, `prefix_changed` a
changed prompt prefix, and `tools_changed` changed tool definitions. An observed
miss with insufficient evidence for a cause is `unexplained`. These explain
observable losses, rather than proving the provider's internal cache state.
An unpriceable miss keeps its call count and has no dollar estimate.

## Price freshness

When a used dated price entry was verified more than 30 days before the report's
newest call, the report warns with the model, effective date and verified date.
The threshold is `ledger.PriceFreshnessWindow`; the verified date means midnight
UTC. Freshness uses the report's newest data, not today's clock. Re-reading old
sessions later therefore does not create a new warning. Each dated entry is
checked independently; the table's top-level version cannot conceal an old
verification. Human warnings go to stderr. JSON warnings go in `warnings`.

## JSON version 1

The stable contract is the `reportDocument` Go type and its nested types in
`cmd/omni/report.go`, pinned by synthetic recording goldens under
`cmd/omni/testdata/report/golden/`. All documented keys are emitted unless
explicitly optional. New optional keys may be added within version 1.

| Key | Type and meaning |
|---|---|
| `schema_version` | Integer, currently `1`. |
| `since` | UTC RFC3339 timestamp, or `null` for a single session. |
| `until` | UTC RFC3339 report time, the inclusive upper boundary. |
| `newest` | UTC RFC3339 newest included call time, or `null` without calls. |
| `price_version` | Embedded price table's review date (`YYYY-MM-DD`). |
| `total` | Aggregate described below. |
| `sessions` | Array of aggregates, each with `id` and `agent` strings. |
| `warnings` | Array of objects with `code` and `message` strings; optional `session`, `model`, `effective`, `verified` strings. Current codes: `stale_price`, `no_recording`. |

Each aggregate has:

| Key | Type and meaning |
|---|---|
| `calls` | Integer number of included model calls. |
| `cost_usd` | Known USD subtotal, or `null` if no calls can be priced. An empty, known session totals zero. |
| `cost_complete` | Boolean; false means the known dollars are a floor or unknown. |
| `tokens` | Object of integer observed counts: `input`, `cache_write`, `cache_read`, `output`. |
| `tokens_complete` | Boolean; false means some usage is unknown or flagged. |
| `cache_hit_rate` | Fraction between 0 and 1, or `null` when input usage is unknown or zero. |
| `unpriced` | Array of objects: `model`, `tier` strings, `calls` integer and `tokens` object with the same four classes. Groups sort by model, then tier. |
| `miss_causes` | Array of objects: `cause` string, `calls` integer, `extra_cost_usd` known subtotal or `null`, and `unpriced_calls` integer. Sorts by descending known extra dollars, then cause; entirely unpriced causes sort last. |

All collections are arrays, including when empty. Dollar fields are JSON numbers
in USD, with no rounding guarantee; human dollars show four decimal places.
Do not interpret a `null` amount as zero. When `unpriced_calls` is positive, a
cause's known dollar subtotal is also a floor.

Exit codes: **0** for a report (including an empty report or warnings), **2**
for report usage errors, and **66** for no such recorded session, matching
`omni sessions request`. File-read failures use the existing CLI error handling.
