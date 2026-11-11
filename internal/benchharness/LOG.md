# Benchmark log

One dated entry per real run, newest first. Add entries; don't rewrite old ones. Each names the
omni commit, harness versions, model, task set, limits and anything that makes the numbers
untrustworthy. Per-run tables are in the campaign's `report.md` (under `bench-out/`, which is
git-ignored; the numbers below are copied from it).

## 2026-11-10 (second run, "v5"): free-tier subset on `90cf0a12`, N=3, measuring the prompt-budget change

Same model, subset, N and arm as the first 11-10 entry below, run on main at `90cf0a12d5ca` (clean). The
difference from that run is `9d6212b9`: tool results sent as plain text (projection v5), fields the model
never uses dropped, and 410 bytes of tool-description guidance moved out (the search 200-line limit, the
read paging rule and unknown-field refusal are now learned only when hit).

- omni `90cf0a12d5ca`, opencode `1.19.5` (the same npm `opencode-linux-arm64` binary, sha256 `dab85b46f4ea...`, via `--opencode-bin`).
- Command (key sourced from a mode-600 env file `<file>`, never printed; run from the repo root):
  `go run ./cmd/omni-bench run --tasks internal/benchharness/repotasks-public --set repo --only @free-tier --harness omni-native,opencode,control-null,control-oracle --n 3 --model nvidia/nemotron-3-ultra-550b-a55b:free --model-class hosted-free --model-url https://openrouter.ai/api --key-env OPENROUTER_API_KEY --opencode-bin <npm opencode 1.19.5 binary> --history <out>/history.jsonl --out <out>/campaign`
  with `<file>` loaded into the environment first. Default `--max-calls-total` (900), not raised. One campaign, 20:43 to 21:16 (33 min),
  no 429 waits, no call-capped or unscored run. **375 calls** (omni 191, opencode 184). No containers left behind.
  The output is outside any worktree: `/Users/vigneshaigal/Projects/ergonlabs/omni-bench-out/2026-11-10-v5/` (`campaign/` with `report.md`, `runs.jsonl`, per-run `wire/` and `trace-0.tar`; and `history.jsonl`).
- Free-tier requests used today: 374 (first run) + 375 = 749 of 1,000.

| harness | pass | pass rate (CI over tasks) | calls mean | wall s mean | cache hit | uncached per run |
|---|---|---|---|---|---|---|
| control-null | 0/24 | 0.00 | 0 | 0.0 | n/a | n/a |
| control-oracle | 24/24 | 1.00 | 0 | 0.1 | n/a | n/a |
| omni-native | 13/24 | 0.54 (0.25 to 0.83) | 8.0 | 31.1 | 13.7% | 24.1k |
| opencode | 12/24 | 0.50 (0.17 to 0.83) | 7.7 | 26.8 | 53.1% | 26.3k |

omni-native minus opencode: +0.04 pass (0.00 to +0.17); +4.3 s (-2.2 to +9.7).

Per task (of 3), omni-native / opencode, mean calls per run in brackets: h02 2 / 1 [9.7 / 7.3], h04 0 / 0
[6.7 / 6.3], h05 2 / 2 [8.3 / 9.0], h06 0 / 0 [7.0 / 7.7], t01 3 / 3 [8.7 / 7.3], t04 3 / 3 [7.3 / 7.7],
t07 0 / 0 [7.3 / 8.0], t11 3 / 3 [8.7 / 8.0]. h04, h06 and t07 fail for both again.

Against the first 11-10 run (omni-native, same 24 runs by task):

| | 11-10 (`ac90d0de0920`) | now (`90cf0a12d5ca`) |
|---|---|---|
| pass | 12/24 | 13/24 |
| calls per run | 7.5 (180 calls) | 8.0 (191 calls) |
| prompt tokens per run (uncached + cache read) | 27.8k | 27.9k |
| prompt tokens per call | 3,712 | 3,507 (-5.5%) |
| cache hit | 21.0% (140,288 read) | 13.7% (92,064 read) |
| uncached per run | 22.0k | 24.1k (+9.5%) |

**The cache study's prediction did not hold.** It said v5 would give a 19 to 21% hit rate and about 21k
uncached tokens per run; the run gave 13.7% and 24.1k. The per-call prompt did get smaller (-5.5%), so
more calls fall short of the provider's 4,384-token cache block, which fits a lower hit rate; but total prompt
tokens per run are unchanged because omni made 0.5 more calls per run, and uncached per run rose, not fell.
This run shows no saving in uncached input from `9d6212b9`. How much of the hit-rate drop is the
change and how much is the provider's cache behaving differently on the day is not shown by one run (the free
provider's cache is not under our control; opencode's hit rate stayed at 53 to 55%).

Within noise: the pass counts (13/24 vs 12/24 for omni, and omni vs opencode: +0.04, interval 0.00 to
+0.17, 8 tasks); calls per run 7.5 to 8.0 (about one task-run's difference of 0.5 over 24 runs; h02 alone moved 8.7 to 9.7);
wall time (33.0 to 31.1 s). Not obviously noise, but a single run: the hit rate (21.0% to 13.7%, 48k fewer
cache-read tokens) and uncached per run (+2.1k).

Counts from the recorded responses (`wire/*.response.sse`) and the session logs in each run's `trace-0.tar`,
24 omni-native runs, 191 calls, 66 reads, 18 searches, 30 edits:

- Edit-anchor misuse (a `LINE:HASH|text` block pasted as `start`/`end`): **6 of 30** `edit` calls, in 5 of 24 runs
  (h04 2, h05 1, t01 1, t04 1), against 11 of 27 calls in 11 of 24 runs on 11-10. Fewer, but this is the
  model's habit, not something `9d6212b9` touches; one of the six (h04 run 2, a pasted block with no `end` and no text)
  was refused with a clear error and redone.
- Confusion from the new format or lost guidance: **none seen.** Search hit the 200-line limit in 0
  of 18 calls (largest result 76 matches), so the moved-out limit never mattered. 0 reads were paged (every
  read returned the whole file, `endLine == totalLines`). 0 unknown-field refusals. 3 of 30 edits were rejected: 2
  `anchor_stale` (h02 runs 1 and 2, the same off-by-one line number, 15 for 14; the reply's `fresh_anchors` let the model redo
  it in one call) and the `invalid_input` above. No run re-read a file it had just read: the 6 repeat reads (h02 run 1,
  t01 runs 2 and 3) each follow an edit, to check the result.
- What the model was sent is not in the recording (`wire/` has responses only), so "confused by the format" is judged from what it did next, not from the text it saw.

What this can't show: anything about a frontier model, held-out tasks or paid-token cost.

## 2026-11-10: nvidia/nemotron-3-ultra-550b-a55b:free (OpenRouter), free-tier subset again, N=3

Re-run after the four fix batches that reached main since 11-09 (edit-anchor range reading and batched
reads, cut-off tool-call answers, refusal of label-written and left-out-text edits, string numbers/booleans,
`read` on a directory, `search` `hidden`/`mode`). Same model, task subset, N and arm as the 11-09 entry.

- omni `ac90d0de0920` (clean). Main had moved on to `9d6212b9` (the prompt-budget changes) by the time this was logged; those are not measured here. opencode `1.19.5` (the same npm `opencode-linux-arm64` binary as 11-09, via `--opencode-bin`)
- Command (key sourced from a mode-600 env file, never printed):
  `go run ./cmd/omni-bench run --tasks internal/benchharness/repotasks-public --set repo --only @free-tier --harness omni-native,opencode,control-null,control-oracle --n 3 --model nvidia/nemotron-3-ultra-550b-a55b:free --model-class hosted-free --model-url https://openrouter.ai/api --key-env OPENROUTER_API_KEY --opencode-bin <npm opencode 1.19.5 binary> --history <file> --out <dir>`
  Default `--max-calls-total` (900), not raised. One campaign, 20:34 to 21:13 (39 min), no image rebuild
  collisions this time. **374 calls** (omni 180, opencode 194), no 429 waits, no call-capped or unscored run.
- Key: found in no file under the output dir or `internal`. No containers left behind.

| harness | pass | pass rate (CI over tasks) | calls mean | wall s mean | cache hit |
|---|---|---|---|---|---|
| control-null | 0/24 | 0.00 | 0 | 0.0 | n/a |
| control-oracle | 24/24 | 1.00 | 0 | 0.1 | n/a |
| omni-native | 12/24 | 0.50 (0.17 to 0.83) | 7.5 | 33.0 | 21.0% |
| opencode | 11/24 | 0.46 (0.12 to 0.75) | 8.1 | 29.2 | 55.0% |

omni-native minus opencode: +0.04 pass (-0.08 to +0.25); +3.8 s (-4.0 to +12.1).

Per task (of 3), omni-native / opencode, mean calls per run in brackets: h02 2 / 1 [8.7 / 8.0], h04 0 / 0
[6.7 / 6.7], h05 1 / 1 [7.0 / 9.0], h06 0 / 0 [7.7 / 8.0], t01 3 / 3 [6.7 / 7.3], t04 3 / 3 [8.0 / 8.0],
t07 0 / 0 [6.3 / 8.0], t11 3 / 3 [9.0 / 9.7].

Fix-specific counts, from the recorded model responses (`wire/*.response.sse`) of the 24 omni-native runs:

- Edit-anchor misuse: models still pasted `LINE:HASH|text` blocks as `start`/`after` anchors in **11 of 27**
  `edit` calls, in 11 of 24 runs (h04 1, h05 3, h06 2, t04 1, t07 1, t11 3). They are now read as the range they
  name; this is the old extra-call cause, which the fix absorbs and does not prevent. No edit text with every
  line labelled (the case batch B refuses) was sent, and no refusal text appears in any request.
- Cut-off tool calls: 0 (no `max_tokens`/`length` stop in 180 omni and 194 opencode responses), so the
  cut-off answer from batch A was never exercised.
- Cache hit: omni-native 21.0% (140,288 read of 668,096 prompt tokens), opencode 55.0%; omni was 32.2% and
  opencode 52.5% on 11-08. omni's cache hit is lower than before, not higher. Not investigated here.

Against earlier runs: calls per run fell for omni-native, 9.8 (11-08 and 11-09) to 7.5, and opencode's rose
a little, 7.4 / 7.6 to 8.1; omni now uses fewer calls than opencode, where it used more. That is a drop of
about 2 calls per run over 24 runs and is the one difference here that looks larger than run-to-run
spread, but the 11-08 set had 21 tasks and the others 8, and the fixes were not tested one at a time, so
which fix did it is not shown. Pass rate: omni 12/24 here against 14/24 on 11-09 (11-08: 50/63 on all
21 tasks) and opencode 11/24 against 11/24 (49/63). The 11-09 to 11-10 omni difference (t07 1 to 0, h02 3 to 2)
is two runs and, with 8 tasks and N=3, within noise; so is omni-vs-opencode (+0.04, interval -0.08 to +0.25).
h04, h06 and t07 fail for both harnesses again, as in every earlier run. No pass-rate change from the
fixes can be shown at this size.

What this can't show: anything about a frontier model, held-out tasks, or paid-token cost.

## 2026-11-09: nvidia/nemotron-3-ultra-550b-a55b:free (OpenRouter), 8-task free-tier subset, N=3

First routine run under the new campaign call cap. Same model, harness versions and arm as the
2026-11-08 entry.

- omni `29452db58eaf-dirty` (worktree uncommitted: the call cap, `@free-tier` subset and their tests)
- opencode `1.19.5`, the npm `opencode-linux-arm64` tarball fetched into a scratchpad, `dist.integrity`
  sha512 checked against the registry before use, passed with `--opencode-bin`
- Model `https://openrouter.ai/api#nvidia/nemotron-3-ultra-550b-a55b:free`, class `hosted-free`, no digest.
- Tasks: `--only @free-tier`, the 8 tasks listed in `repotasks-public/free-tier.subset` (each with its
  reason): h02, h04, h05, h06, t07 (where the last run differed or failed) and t01, t04, t11 (easy sanity
  checks). All public and dev. Harnesses: omni-native, opencode, control-null, control-oracle.
- N=3. `omni-bench estimate` on a 4-run dry run (t01 and h04, N=1, 27 calls, `bench-out/l10-dry-2026-11-09`)
  projected about 324 calls at N=3 and about 540 at N=5. N=5 would have fit under 650 on that figure, but
  the dry run had only two tasks and the 11-08 means (9.8 and 7.4 calls a run) put N=5 near 690, so N=3 it was.
- Cap: `--max-calls-total 700`. Calls made: **418** across the two campaigns below (323 + 95), plus 27 in the
  dry run: **445 today**. The cap never stopped anything (no run was `call-capped`). 4 of the 418 calls failed.
  Runs that call a model: 48 in all (36 in the first campaign, 12 in the second).
- Two campaigns, not one. In the first (`bench-out/l10-free-tier-2026-11-09`, cap 700) the pinned Docker
  images of h04 and h06 stopped existing partway through ("No such image sha256:4e5f..." and
  "...e877...", all runs of those tasks at once, 72 `error` entries with 0 calls, retried to the limit of
  3). Their tags had been moved at 12:38 (`LastTagTime`) to images that were not the ones this campaign built:
  another session on this machine, running at the same time, rebuilt the same `omni-bench/<task>:arm64` tags. h04 and h06 were run again as `bench-out/l10-free-tier-2026-11-09-h04-h06` (cap 377 = 700 - 323, so
  the 700 total held across both). The other 6 tasks come from the first campaign. Nothing was pruned. The two
  campaigns used different image builds of the same Dockerfiles, so h04 and h06 are not from the same pins as
  the rest.
- Wall time: first campaign 12:37 to 13:31, second 13:31 to 13:39. Two runs of t01 hit the 600 s agent limit
  with 5 and 3 calls (omni-native passed, opencode failed): free-tier calls were taking minutes between
  about 12:51 and 13:11, with no 429s. Later t01 runs took 17 to 285 s.
- Key: read host-side from `OPENROUTER_API_KEY` (`--key-env`), sourced into the run's environment only.
  A grep of `bench-out`, `internal`, `cmd` and the scratchpad for the key found it in no file. No containers
  were left behind.

Combined over both campaigns (the per-campaign `report.md` files hold the intervals; they are not combined):

| harness | pass | pass rate | calls mean | wall s mean |
|---|---|---|---|---|
| control-null | 0/24 | 0.00 | 0 | 0.0 |
| control-oracle | 24/24 | 1.00 | 0 | 0.1 |
| omni-native | 14/24 | 0.58 | 9.8 | 59.3 (includes one 600 s run) |
| opencode | 11/24 | 0.46 | 7.6 | 49.6 (includes one 600 s run) |

Per task, omni-native / opencode (of 3): h02 3 / 1, h04 0 / 0, h05 1 / 2, h06 0 / 0, t01 3 / 2, t04 3 / 3,
t07 1 / 0, t11 3 / 3.

Against 11-08: h04 and h06 failed for both again, and t07 failed for opencode again but omni passed once.
h05 went the other way (opencode 2/3, omni 1/3), so its 11-08 difference was noise or a pair that swaps.
h02 was omni 3/3 here; the 11-08 entry records omni 1/3 and opencode 1/3. The sanity tasks were not all clean: t01 opencode failed once, at the 600 s
limit. 8 tasks and N=3 can't separate 14/24 from 11/24, and the 11-08 conclusion stands: no difference in
pass rate can be told from noise.

Odd: the report's "What this can and can't show" still lists the Terminal-Bench held-out tasks for the
`repo` set (as in 11-08); the cap note is new ("limited to 700 model calls in all and made 323, so the cap
did not stop it").

What this can't show: anything about a frontier model, held-out tasks, or paid-token cost.

## 2026-11-08: nvidia/nemotron-3-ultra-550b-a55b:free (OpenRouter), 21 public tasks, N=3

First real run of `omni-bench` on a hosted free model. Same model as the 2026-11-06 entry in
`evals/harness-compare/LOG.md`.

- omni `faba6a7bb566-dirty` (the worktree was uncommitted, so the label says dirty)
- opencode `1.19.5` (npm `opencode-linux-arm64`, glibc build; `dist.integrity` sha512 verified;
  never installed or put on PATH, pointed at with `--opencode-bin`)
- Model `https://openrouter.ai/api#nvidia/nemotron-3-ultra-550b-a55b:free`, class `hosted-free`.
  No digest exists; the provider can change what answers to that name.
- Tasks: the 21 `repotasks-public` tasks (15 base, 6 hard), all `public` and `dev`. No private or
  held-out task was sent to the provider. Harnesses: omni-native, opencode, control-null,
  control-oracle. 252 runs, 126 of which call the model.
- N=3, not 5. OpenRouter's free tier has an account-wide daily cap that stopped the earlier
  mini-swe-agent run at t07 (2026-11-07), and the cap was unknown. At N=3 the run made about
  1,100 model calls (mean 9.8 and 7.4 per run, 63 runs each). It saw no 429 stall beyond one 5 s wait per harness, so N=5 would likely
  have fit. A later run can use N=5.
- Wall time: 74 min from the first image build (15:09) to the report (16:23), including building
  the 21 task images; runs are one at a time.
- Key: read host-side from `OPENROUTER_API_KEY` (`--key-env`), added by a loopback hop after the
  recorder, scrubbed from responses. Containers had no network. A grep of `bench-out`, `internal`,
  `cmd` and the run logs for the key found it in no file. omni-native used no real credentials: its
  config points at the in-container relay and the key is added host-side.

| harness | pass | pass rate (95% CI over tasks) | wall s mean (SD) | calls mean | cache hit | diff files / lines |
|---|---|---|---|---|---|---|
| control-null | 0/63 | 0.00 | 0.0 | 0 | n/a | 0 / 0 |
| control-oracle | 63/63 | 1.00 | 0.1 | 0 | n/a | 1.0 / 7.1 |
| omni-native | 50/63 | 0.79 (0.62 to 0.95) | 29.5 (17.7) | 9.8 | 32.2% | 1.0 / 4.8 |
| opencode | 49/63 | 0.78 (0.59 to 0.95) | 20.5 (6.2) | 7.4 | 52.5% | 1.0 / 4.2 |

omni-native minus opencode: +0.02 pass (-0.05 to +0.08) over 21 tasks; omni-native was 9.0 s
slower per run (+3.8 to +15.4). No difference in pass rate can be told from noise here.

Tokens (all runs of the arm). omni-native: 1,852,453 uncached, 881,184 cache read, 76,172
output, cache write unknown. opencode: 1,601,079 uncached, 0 cache write, 1,766,752 cache read,
51,209 output. Cost is zero in fact (free model), but the report prints "unknown": 614 omni-native
and 466 opencode calls carry no price, and an unknown is not zero.

Per task: both harnesses pass 3/3 on 14 of 15 base tasks and 3/3 on h01 and h03. Neither passes
t07 (0/3 each: both fix the stripping but keep `split('=')`, so the hidden "value contains =" case
fails), h04 (0/3 each) or h06 (0/3 each). h02: omni 1/3, opencode 1/3. h05: omni 1/3, opencode
0/3. The whole difference in total passes (50 against 49) is one extra omni pass, on h05.

Flags: none. Hosted-model rate limits: one 5 s wait per harness, no run refused, no run unscored.
Report caveats apply as printed: dev split, N=3 below the 5 a comparison needs, 21 tasks so
intervals are wide, a free model's results are regression signals and not evidence about a
frontier model, and 4 harnesses give 6 comparisons.

Odd things, in the order they happened:

- The first campaign died at 09:03 when the Mac's disk filled (ENOSPC) with Docker's store; Docker
  Desktop's containerd store was damaged and the user restarted Docker. About 40 runs had been
  journalled, many as `error` from the full disk. Resuming was refused ("different pins") because
  the image IDs changed after the rebuild. The partial campaign is kept at
  `bench-out/l10-aborted-diskfull`; the numbers above come only from the fresh campaign
  `bench-out/l10-2026-11-08`. Nothing was pruned or removed by hand.
- omni-native first failed with `session.create: internal error`. bubblewrap refuses a `bwrap`
  that is not root-owned, and `docker cp` kept the Mac user's uid. `Docker.CopyIn` now copies
  regular files as root. The daemon log now goes to `serve.log` in the traced home, which is how
  this was found.
- `test-file-edited` fired falsely on Python bytecode (`__pycache__`, `.pyc`). `Examine` ignores
  bytecode now.
- The workspace test dir is `checks/`, not `tests/`, because the gate's hidden-path probe flags
  `/tests/test`. The task text says `checks`.
- opencode ran for real and needed ripgrep, so the runner now copies `rg` from its tools image into
  its container, as it does for omni. No `git` is in the task images; agents had none.
- The earlier smoke runs (t01 and h02) agreed with the full run: omni passed both, opencode failed
  h02.

What this can't show: anything about a frontier model, held-out tasks, or the harnesses' cost on
paid tokens.
