# Benchmark log

One dated entry per real run, newest first. Add entries; don't rewrite old ones. Each names the
omni commit, harness versions, model, task set, limits and anything that makes the numbers
untrustworthy. Per-run tables are in the campaign's `report.md` (under `bench-out/`, which is
git-ignored; the numbers below are copied from it).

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
