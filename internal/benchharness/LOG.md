# Benchmark log

One dated entry per real run, newest first. Add entries; don't rewrite old ones. Each names the
omni commit, harness versions, model, task set, limits and anything that makes the numbers
untrustworthy. Per-run tables are in the campaign's `report.md` (under `bench-out/`, which is
git-ignored; the numbers below are copied from it).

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
