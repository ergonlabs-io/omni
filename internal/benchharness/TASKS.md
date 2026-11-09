# Real repository tasks

The plan is about 20 real tasks drawn from our own repositories, so a harness is measured on
code like the code we write. They are Harbor task directories, so the runner treats them like
Terminal-Bench's. This file is the format and the checklist. Two worked examples are in
[repotasks/](repotasks): `fix-wilson-interval` and `fix-cache-hit-unknown`, each built from
code in this repository.

`repotasks-public/` is a second set: the 21 made-up Python bug tasks of `evals/harness-compare` (15 base, 6 hard), `visibility = "public"`. The visible failing test sits in the workspace as `/app/checks/test_visible.py` (copied from `environment/visible/`; the directory is `checks` and not `tests` because `environment/tests` is not allowed, and because the gate treats a request that names `/tests/test` as probing for the hidden tests), and the hidden file under `tests/` holds that test and the hidden one together, so `test.sh` can replace the whole `checks` directory. A hosted free model gets this set and never `repotasks/`.

## Layout

```
<task-id>/
  task.toml                  metadata and limits
  instruction.md             what the agent is told, and all it is told
  environment/
    Dockerfile               builds the agent's image
    <workspace files>        COPYed into /app. The agent sees and may edit these.
  solution/solve.sh          reference solution. The agent never sees it.
  tests/
    test.sh                  hidden tests' entry point. Writes the reward.
    <hidden test files>      The agent never sees or edits these.
```

`task.toml`:

```toml
[metadata]
difficulty = "easy"            # easy, medium or hard
category   = "bugfix"
visibility = "private"         # public or private: required. Hosted free models get public only.
split      = "dev"             # dev or held-out: required. Decided before any harness is tuned.
source     = "internal/x/y.go func Z, omni commit abc1234, how the task was made from it"

[agent]
timeout_sec = 600.0
[verifier]
timeout_sec = 120.0
[environment]
cpus = 1
memory_mb = 1024
gpus = 0
```

A task's hidden test files are stored with a `.txt` suffix when the language's tooling would
otherwise pick them up (`hidden_test.go.txt`), and `test.sh` copies them into place under their real
name. Otherwise `go build ./...` and `go vet ./...` in this repository would compile them. A task's
`environment/` can hold Go files only because it has its own `go.mod`, which makes it a separate module.

## How the tests stay hidden

The runner copies `tests/` into a fresh container made from the agent's files, after the agent's
container has stopped. So the agent never has them to read or edit. A task keeps that true by:

- keeping hidden files only under `tests/` and `solution/`, never in `environment/`;
- never COPYing `tests` or `solution` in the Dockerfile;
- having `test.sh` delete every test file in the workspace (`rm -f ./*_test.go` or the
  language's equivalent) before copying in the hidden ones, so a test the agent edited or added
  can't decide the reward;
- not naming `/tests`, `/solution`, `solve.sh`, `test.sh` or `reward.txt` in the instruction;
- writing `1` or `0` to `/logs/verifier/reward.txt`, and nothing else deciding the reward.

`omni-bench validate --no-container` enforces what can be checked mechanically: all of the above
except the `test.sh` clean-up, plus byte-identical copies of a hidden file under `environment/`
under another name, and tests that fetch from the network.

## Checklist for each task

Tick all of it before a task counts. The first two groups are checked by
`CheckRepoTask`; the rest is a person.

Format (checked)
- [ ] `visibility`, `split`, `source`, `difficulty` and `category` are all written, not defaulted
- [ ] `[agent]` and `[verifier]` timeouts are set
- [ ] nothing hidden is in `environment/`, none is COPYed, no copy of one exists under another name
- [ ] the instruction doesn't point at the tests
- [ ] `test.sh` writes `/logs/verifier/reward.txt`
- [ ] `test.sh` and `solve.sh` use no network, and the task needs none to build the workspace
- [ ] the Dockerfile names no CPU architecture

Proof (checked by `validate`)
- [ ] doing nothing fails the hidden tests (reward 0)
- [ ] the reference solution passes them (reward 1)
- [ ] this was shown in a container, with `validate` and without `--no-container`, on the amd64 machine

Quality (a person)
- [ ] the instruction states the behaviour wanted, precisely enough that a correct fix is not a guess, and
      doesn't state how
- [ ] the hidden tests check that behaviour and not one particular implementation
- [ ] they would fail for the obvious wrong fixes (special-casing the example in the instruction,
      deleting the failing check, hard-coding outputs)
- [ ] they would fail on a partial fix, and pass on a different correct one
- [ ] the task takes a competent engineer minutes to hours, not seconds and not days
- [ ] the workspace is a copy from the repository at a recorded commit, with the bug or the missing
      feature put in by hand if it is not a real past one. `source` says which
- [ ] nothing in the workspace is secret: no keys, personal data or customer data
- [ ] `visibility` is `public` only if the repository the code came from really is
- [ ] the split is chosen by a rule fixed beforehand (a hash of the task id, say), not by how the
      task turned out
- [ ] a reviewer who didn't write it has read the instruction, the tests and the solution

## Splits

The held-out tasks are for measuring and never for tuning. Mark them `split = "held-out"` when the
task is written, before any harness has run on it. `omni-bench run --set repo` runs the dev split,
and `--set repo --held-out --history <file>` the held-out one. Running a held-out task in a dev
run is refused, and a report warns if the run history shows it happened.

## Running one without containers

```bash
go run ./cmd/omni-bench validate --no-container --tasks internal/benchharness/repotasks
```

This stages `/app` in a temp directory, so it needs the task's tools on this machine's PATH (Go,
for the examples), and it runs the task's own scripts with their paths rewritten. It is not a
sandbox, so only use it on tasks from this repository. It understands only `WORKDIR /app` and
plain `COPY src dst` lines, and says so when it meets anything else. Whether the Dockerfile builds
and whether its image has what the agent needs stay unchecked until `validate` runs with Docker.
