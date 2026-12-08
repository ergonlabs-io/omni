---
title: Segment routing
summary: Run a session's fresh child sessions on a cheaper model, only on an eval receipt, and see what it saved.
last_updated: 2026-12-07
related:
  - ../eval/
  - ../report/
  - ../cli/
---

# omni eval route

:::caution[Experimental]
This isn't part of the 1.0 release. It may change or be removed, and its commands run
only with `OMNI_EXPERIMENTAL=1` set.
:::

```sh
omni eval fork <child-session> --at 0 --variant model=claude-haiku-5-5 --baseline --json > haiku.json
omni eval route add haiku.json --arm model=claude-haiku-5-5
omni eval route list
omni eval route remove <receipt>
```

## A session keeps its model

A session runs on one model for its whole life. Once that model has answered, nothing
moves the session to another: not a change to its project's settings, not a peer, not
a route. The prompt cache belongs to one model, and so does what the model wrote, so a
switch would at best rebuild the cache and at worst hand one model another's
reasoning. A session that follows its project's model takes a new one only until its
model first answers; after that its log says the project's new model is for new
sessions. To use another model, start a new session or fork this one.

## What a route moves

Only a child a session starts with nothing but its task (`spawn` without `fork`), that
would run on the session's own model. Its context is fresh, so another model costs
nothing to warm up. Never routed:

- the session itself;
- a forked child, which carries the session's context and cache;
- a session woken by a peer, which replays the whole context;
- compaction, which stays on the session's model while the cache is warm;
- a child whose `spawn` call names a model, or when `native.subagent_model` is set:
  that choice stands.

## The receipt

`omni eval route add` takes the JSON report of `omni eval fork --baseline` and the name of
the arm that ran the other model. The receipt it keeps says what was replayed (the
session, turn and log position, and a hash of the prompt), the two models, the paired
success counts, the paired cost difference with its interval, the price table, and a
hash of the report. A route is refused when its receipt:

- is missing, or was edited after it was made;
- compares other models than the route's;
- started from a turn other than 0, so it replayed context;
- has no baseline, changed the prompt as well as the model, or has under 5 pairs;
- shows a baseline that never succeeded, or a cheaper model that lost more pairs than
  it won;
- has a run without a price, or a cost interval that doesn't lie wholly below zero;
- is older than 30 days, or was priced with another price table.

The check runs again every time a child would be routed. A route whose receipt has
gone stale isn't used: the child stays on its parent's model, and the parent's log says
why (`route_refused`).

## What it saved

A routed child's log starts with a `routed` notice naming both models and the receipt.
`omni report` prices that child's calls on the model it ran on and on its parent's,
for the same tokens, and shows the difference per session and in total (`routing` and
`routed` in `--json`). Holding the tokens fixed is a simplification: another model would
have used a different number, which is what the receipt measured.

Routes live in `routing/routes.json` in omni's home, which no session's commands can
reach.
