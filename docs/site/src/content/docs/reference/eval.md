---
title: Replay as eval
summary: Fork a recorded native session at a turn, re-run variants of it, and compare them with confidence intervals and an honest account of the sample size.
last_updated: 2026-12-07
related:
  - ../cli/
  - ../report/
  - ../../sessions/recorded-sessions/
---

# omni eval

:::caution[Experimental]
This isn't part of the 1.0 release. It may change or be removed, and its commands run
only with `OMNI_EXPERIMENTAL=1` set.
:::

```sh
omni eval fork <session> --at 2 --variant model=claude-haiku-5-5 --baseline
omni eval fork <session> --at 0 --variant model=a --variant model=b --baseline --runs 10
omni eval fork <session> --at 3 --variant 'prompt=Fix it without touching the tests' --baseline --json
```

`omni eval fork` turns a recorded native session into an experiment. It goes back
to just after one of the session's turns, takes what the session was given next,
and runs that again from there: once per run, for each arm you ask for. The
report says what changed between the arms, and how much the number of runs lets
anyone conclude from it.

It works on native sessions only, because they keep checkpoints of the files they
changed. A wrapped Claude Code or Codex session has none.

## Where it forks

`--at <turn>` counts turns as `omni revert --list` does: `1` is the state after
the session's first turn, and `0` is before the session did anything. `omni eval`
needs that turn to have ended in the log.

Two things are taken from there:

- **History.** The fork copies the session's log through the end of turn N, the
  way `session.fork` does, and starts a session of its own on it.
- **Files.** The checkpoint after turn N is written into a **scratch folder made
  for each run**. The session's own project folder is never read from or written
  to by a run. A fork gets that scratch folder as its only folder: it has none of
  the write access its source had, and anything the copied history had granted
  elsewhere (write access to another folder, network, git settings) is taken back
  before its first turn. A scratch folder is removed when its run ends.

The input each run is given is the first message the recorded session received
after turn N. So `--at 1` re-runs the session's second turn from the state the
first one left. `--prompt <text>` replaces it for every arm, and is needed when
turn N was the session's last and there is nothing after it.

Checkpoints don't hold secrets by name (such as `.env`), anything `.gitignore`
names, `node_modules`, or files over 16 MiB, so a run starts without them. The
report says how many files that is. The frozen conversation still names the
original folder, and a run that reaches for it by absolute path is refused by the
sandbox, which is not what the recorded run did. Treat that as a difference
between the experiment and the recording.

## Arms and variants

An arm is a set of runs. `--variant` makes one, and takes:

| Setting | Meaning |
|---|---|
| `model=<id>` | Run on this model instead of the recorded one. Refused if its API style differs from the recorded history's, as a fork is. |
| `prompt=<text>` | Give this input instead. |
| `model=<id>;prompt=<text>` | Both. |

Nothing else is a variant yet: a setting that is not listed is refused by name,
because one that was quietly ignored would give an arm that changes nothing.

`--baseline` adds the arm that changes nothing: the session re-run as recorded.
Variants are compared with it, and only with it. Without `--baseline` the arms
are reported on their own with no comparison.

`--runs <n>` is runs per arm, from 5 to 100 (default 5): fewer than five say
nothing. Run *i* of every arm is a pair, with the same start and the same input.
Runs go one at a time, and the arms take turns inside each round, with the order
rotating, so that nothing that drifts over time favours one arm.

## Before it starts

Every run is a native session under your normal config, budget, sandbox and
credentials rules, and is recorded like any session.

- It refuses to start unless `omni.conf` sets a per-session cap,
  `budget.session_max_tokens` or `budget.session_max_dollars`.
- It says how many sessions it will start and the most model calls they could
  make (arms × runs × `native.max_steps`; compaction can add some), then asks.
  `--yes` answers for you, and is required when stdin is not a terminal.
- `--timeout <duration>` (default 15m) bounds one run. A run that is still going
  is interrupted and counted as not finished, which is also what happens to a run
  that waits for an approval nobody gives.

Native sessions use no real credentials until the sandbox review that unlocks
them, so what you can run against today is a local or fake backend.

## Outcome checks

A check reads a run's log and says `pass`, `fail` or `unknown`. A run is a
**success** if every selected check passed. `--check tests,finish` is the default.

| Check | Passes when |
|---|---|
| `tests` | The last command that ran tests came after the last edit, and exited 0. It is `fail` with a non-zero exit, or if the last test run was before the last edit; `unknown`, which is not a pass, if no test command ran. The exit status is the one in the recorded tool result. |
| `finish` | The turn finished. Otherwise the run is `gave_up` (the turn completed but nothing was edited, no test ran, and the last message says it can't), `hit_limit` (a budget, a tree limit, or the turn's model-call cap), `failed`, `interrupted`, or `unfinished` (no end in the log). |

Checks are pluggable in the code: `eval.Register` adds one by name, and it can be
asked for with `--check`.

## The report

```sh
omni eval fork <session> --at 1 --variant model=claude-haiku-5-5 --baseline
omni eval fork <session> --at 1 --variant model=claude-haiku-5-5 --baseline --json
```

Per arm: how many runs were made, the success rate with its 95% **Wilson**
interval, mean cost, tokens, model calls, tool calls and wall time over the runs,
how each check came out, and how the turns ended.

Per variant against the baseline, over the pairs where both runs were made: the
difference in each of cost, tokens, output tokens, model calls, tool calls and
wall time, as a mean with a 95% **paired t** interval; and for success, how many
pairs only the variant succeeded in and how many only the baseline did, with the
exact two-sided sign test on those. A pair loses a side when a run couldn't be
made, and the report says so.

Only the fork's own model calls count: what the copied history cost was paid by the
recorded session. Costs are list prices from the ledger's price table, not what
anyone was billed, and a model with no price makes its runs' cost unknown rather
than zero.

### What the sample size can and cannot show

The report always ends with a section on this, written for the numbers of the
experiment. The things it says are worth knowing before reading any figure above:

- With five runs, only large differences can show up at all. The usual result
  is "consistent with no difference", which means the data can't tell the arms
  apart, not that they are the same. The report gives, for cost, the size of
  difference these pairs could reliably detect (80% of the time) at the spread
  seen.
- A success rate from five runs has a wide interval: 5 of 5 is 57% to 100%, and
  0 of 5 is 0% to 43%. With five pairs the sign test can't reach p<0.05 even if the
  variant wins every pair where the arms differ.
- The t intervals assume the paired differences are roughly normal, which a handful
  of them can't confirm. One unlucky run can move a mean a long way.
- With several variants, each has its own 95% intervals, and looking at all of them
  makes it likelier that one looks different by chance.
- Every run starts from one recorded point with one prompt, so the result speaks for
  this task from here, not for the model in general.

### JSON

`--json` prints one object with `schema_version: 1`. Its fields are `source` (session,
turn, log seq, prompt, model), `arms`, `comparisons`, `limits` and `warnings` (arrays
of sentences), `runs` (every run with its session ID, error if it could not be made,
and observation), `checks`, `price_version` and `level`. `cost_usd` is `null` when no call
could be priced. Intervals are objects with `n`, `mean`, `lo`, `hi`, `sd`, `p`,
`detectable` and `defined`, which is false when there are too few pairs for an
interval. New optional fields may be added without changing the version.

## Exit status

`0` when the experiment ran and was reported. `64` for a usage error, or if it asked
and wasn't told to go ahead. `78` when no per-session budget is set. `69` if the
daemon couldn't be reached, no checkpoints exist for the session, or no run of some
arm could be made at all.
