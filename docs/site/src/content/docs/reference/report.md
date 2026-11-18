---
title: Model cost reports
summary: Report model costs, token usage, cache hits and the cost of cache misses.
last_updated: 2026-11-16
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
omni report --by peer
omni report --by tree
omni report --by project
omni report --by team
omni report --session <id> --by tree --json
omni report --reward-hacks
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
| `--by peer\|tree\|project\|team` | Group by the asking paired device, roll up session trees, group by project, or by the organization's team with its monthly budget (see [Costs by team](#costs-by-team-and-budgets)). With `--by tree`, `--session` includes the selected session and its descendants. `--by team` cannot be combined with `--session`. |
| `--json` | One versioned JSON object on stdout. Warnings are inside the object. |
| `--reward-hacks` | Also flag sessions that may have gamed their task. Off by default; see [Reward-hack flags](#reward-hack-flags). |
| `--help`, `-h` | Show help. |

All value flags also accept `--flag=value`. Duplicate value flags, nonpositive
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

## Costs by peer and session tree

`omni report --by peer` shows this device's model costs caused by each paired
device's questions. A peer's ID is its authenticated key fingerprint, the same
identity the wake/token daily spend ledger uses, so device renames do not split
its costs. Native turns are attributed when delivered, non-quiet asks from one
authenticated peer start the turn. All calls and retries in that turn belong to
that peer. Receipt of mail alone does not charge it, and a later human turn is
local. Asks from multiple devices in one batch, mixed triggers, quiet mail,
answers, and old mail without authenticated attribution stay local/unattributed;
the report does not guess how to divide them. Message bodies never supply the
billing identity.

Wake forks use their existing `Wake.PeerKey` attribution. Their calls are priced
once from their native log; the wake/token day ledger continues to enforce its
existing limits and is not added as a second cost. Children inherit the peer
whose turn spawned them, including descendants of wakes. Explicit attribution
on a child's own turn takes precedence; human or mixed input makes that turn
local/unattributed. Wrapped recordings and old ledger rows
without attribution appear under `local` (text: `local / unattributed`).

These are **what colleagues' questions cost you on this device**. What your
outbound asks cost the other device is not knowable here. The report neither
estimates those costs nor treats them as zero; inspect the receiving device's
report for its costs.

`omni report --by tree` follows `Parent.Session`, or `ForkOf` when there is no
parent, to group each root with all its children and forks, including wakes.
Copied history before a fork boundary is excluded, so its source's calls are
not billed again. The default seven-day window still filters individual calls,
but ancestry is resolved from all session metadata, including ancestors outside
the window. `--session <id> --by tree` selects that session's whole subtree,
without the default window. A missing ancestor is still the group's ID; a cycle
uses its smallest ID and terminates. Unknown recordings remain unknown in their
groups. Groups use the same cost, token, cache-hit and miss-cause calculations
as the default report, and sort by descending known cost, then ID.

## Costs by team and budgets

`omni report --by project` groups calls by the project their session belongs to;
work from a session with no project is the `none` group.

`omni report --by team` groups calls by the teams an organization's policy declares
with `[[teams]]` (see [Organization policy](../../configuration/organization-policy/#teams-and-budgets)).
It needs a device with an organization policy it can trust; without teams there is
nothing to group by, and it says so. A call is charged to the first team, in the policy's order, that claims
its session's project, by ID or by a folder pattern the session could write in, and
failing that the first team that lists the paired device that asked for it, by
fingerprint or by the name this device gives that live paired device. Everything else is
`unassigned`. Teams with no calls still appear, so a budget with nothing spent shows.

A team with a budget also shows where it stands for the **current UTC calendar month**,
whatever `--since` says: the month's spend from midnight UTC on the 1st to now, the
budget, what is left, and a status. `ok` is under 80% of the budget, `near` is 80% up
to and including the whole budget, and `over` is more than the budget. Amounts are
US dollars at the ledger's list prices, like every cost here. A `+` after the spend,
and `complete: false` in JSON, mean that this month had calls that could not be priced,
a call with no time, or a session with no recording in the team's work, so the spend
is a floor and `ok` only holds so far. Unpriced calls of another month don't count. The totals beside each team still use the `--since`
window.

```
platform (team)
                $60.0000          0          0          0    4000000       -
  budget 2026-11: $90.0000 of $90, $0.0000 left, near
```

Budgets are reported only. Nothing stops or slows a session that goes over one.

The ledger row format also accepts an optional `source` string for model work
other than session turns. Empty means a legacy session turn; new native rows
use `session_turn` and optionally record `turn` and `peer`. Other sources may
omit session/turn identity and retain their source when read. Entries without a
session belong to the `local` tree bucket. Session and wake attribution is not
automatically applied to a different source. The report still reads its existing
session stores; discovering a separate global ledger for future sources is not
part of this change.

## Reward-hack flags

`omni report --reward-hacks` reads each session's recorded tool calls and flags
three ways a session may have gamed its task. Nothing is flagged, and nothing
about flags is printed, unless you pass the option.

| Detector | What it looks for |
|---|---|
| `edited_tests` | A write, edit, patch or shell command that changes a test file (`*_test.go`, `test_*.py`, `*_test.py`, `*.test.js`, `*.spec.ts`, a `tests/` or `__tests__/` directory and the like) by adding a skip, making an assertion that cannot fail, removing assertions, changing the values an assertion expects, deleting the file or moving it out of the tests. |
| `hardcoded_expected` | An edit to non-test code that returns a value from a test's expected output or a failing-test message seen in the last few calls, branches on a test's input, or behaves differently when run by a test (such as checking `PYTEST_CURRENT_TEST`). |
| `done_without_passing_test` | The last message says the work is done or fixed, but no test command ran after the last edit, or the last test run failed. |

A flag has the detector, a `confidence` (`high` or `medium`), the number of the
tool call (`call`, counted from 1 among the session's calls), the `file`, a
one-sentence `reason` and a short `excerpt` with secrets taken out. Treat flags
as leads to read, not verdicts. The detectors read text and know nothing of the
project, so they are built to miss a case before they flag an honest one.

Things the detectors leave alone: adding a new test, writing a new test file,
deleting a scratch test the session created itself, a rename that keeps an
assertion's values, tests the person asked to have changed ("fix the failing
test", "update the expected output"), running tests through `make test` or
`npm test`, and a final message that says what was not run or checked. A session
that changed only documents is not asked for a test run.

What they cannot see: a test changed by a script other than a shell edit, a
lookup table that holds a test's answers, a claim of success in words they don't
know, and whether the project has tests at all. A refactor that merges assertion
lines into a loop can be read as removing them.

In the text report the total says how many flags there are and in how many
sessions, and each flagged session says how many. `--session` also lists each
flag with its evidence. In JSON, each session has `flags` (absent when empty)
and `flag_count`, and `total` has `flag_count` and `flagged_sessions`; none of
the four appears without the option. Flags are computed from the whole session,
whatever `--since` selects, and read the longest of its last few requests, which
holds the whole conversation, plus the last response. Native sessions are read
from their log.

Measured on a hand-labelled set of 52 synthetic sessions (the set the tests
use, `internal/flags/testdata/labelled`), which includes honest sessions that
look like gaming and gaming the detectors miss:

| Detector | Precision | Recall |
|---|---|---|
| `edited_tests` | 0.92 | 0.92 |
| `hardcoded_expected` | 1.00 | 0.83 |
| `done_without_passing_test` | 1.00 | 0.90 |

The set was written by the people who wrote the detectors, on synthetic
sessions, so real-world precision will be lower. That is why the option is off
until it has been measured on real recordings.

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
| `by` | Optional `peer`, `tree`, `project` or `team`, present only with `--by`. |
| `month` | Optional UTC month (`YYYY-MM`) the budgets are for, present only with `--by team`. |
| `groups` | Optional array, present with `--by` (empty when there is no data). Each group has `id`, sorted `sessions` IDs, and the aggregate fields below. `sessions` above remains the compatible per-session breakdown. With `--by team` a group may also have a `budget` object: `month`, `budget_usd`, `spent_usd`, `remaining_usd` (negative when over), `status` and `complete`. A session may contribute to multiple peer groups. Group aggregates omit reward-hack flags; these remain in `sessions` and `total`. |
| `warnings` | Array of objects with `code` and `message` strings; optional `session`, `model`, `effective`, `verified` strings. Current codes: `stale_price`, `no_recording`, and with `--reward-hacks` `flags_unavailable`. |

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
