# Harness benchmark runner

Runs one task through different harnesses on the same model, and reports how they
did. It answers one question: how much of an agent's result comes from the harness
around the model?

## How a run works

```
container, --network none                  this machine
┌──────────────────────────┐              ┌───────────────────────────────┐
│ harness ──► relay        │ docker exec  │ tunnel ──► gate ──► omni proxy│──► model
│ 127.0.0.1:18080          │ stdin/stdout │            │        + recorder│    on loopback
└──────────────────────────┘              └───────────────────────────────┘
```

1. A container starts from the task's image. It has no network, no mounts and no
   environment from this machine. Files are copied in by name.
2. The harness works on the instruction. Its only way out is the relay, whose other
   end is the gate. The gate passes model calls and nothing else, pins the model and
   drops any credential.
3. omni's own proxy and recorder sit behind the gate, so every attempt is on the wire
   record, for every harness alike. Numbers come from there and not from the harness.
4. The container is stopped, which kills everything in it. Its files are committed.
5. The hidden tests are copied into a fresh container made from those files. They did
   not exist while the agent ran, so it couldn't read or edit them. Paths it planted
   where the verifier works are removed first.

## Rate limits

The gate waits out a 429, or a 503 or 529 that gives a time. The harness sees a slow
call, and the wait comes off both its wall time and its time limit. A limit that lasts
past `--max-hold` throws the run away unscored, and the campaign comes back to it.
Out of credit is passed on, as waiting can't mend it.

## Campaigns and resuming

Every harness runs every task N times, one run at a time. Pairs share a task and a
replicate, and which harness goes first is decided by a hash. Results go to
`runs.jsonl` as they finish, so running the same command again carries on from there.
`pins.json` holds what the campaign fixed. A resume with a different model digest,
image or harness version is refused.

A run the runner broke is tried up to three times and then left out, and the report
says how many. Those runs and limited ones never count against a harness.

## Task sets

Tasks are Harbor task directories. `sets/tb2.json` fixes a sample of Terminal-Bench
2.0 at a pinned commit, chosen before anything was tuned, by a hash of a fixed seed
and each task's name, keeping the mix of difficulties. It can't be edited by hand:
the held-out set has a checksum that `LoadManifest` verifies.

- **tuning** (10 tasks): a harness may be changed based on these.
- **held-out** (20 tasks): never. Running them takes `--held-out`.
- The other eligible tasks are in neither set, for a later sample.

A task is eligible if its reference solution looks like it works with no network and
it fits this machine. `omni-bench validate` proves it for one task: doing nothing has
to fail, and the reference solution has to pass.

Terminal-Bench tasks allow the internet, and the agents here get none, so scores can't
be compared with the public leaderboard. Tests that download their tools get a network,
after the agent has stopped.

Terminal-Bench images are amd64 only. omni's sandbox can't start under emulation, as
bubblewrap's seccomp filter is refused there, so on an arm64 Mac the runner builds a
task's Dockerfile natively. That isn't always possible: `fix-git` clones a third-party
repo during its build. A real campaign belongs on an amd64 Linux machine, where the
pinned images run as published.

## Adding a harness

Implement `Harness`. `Payload` lists its files, `Start` readies it, `Run` does the
task, and `Residue` names its own paths so they aren't counted as the agent's. It
reaches the model at `Stage.ModelURL`.

## Running it

Whole path on this repo's fixtures, with a scripted model. Needs Docker, no model:

```bash
make bench-fixtures BENCH_OUT=/tmp/bench BENCH_FIXTURE_ARGS="--harness omni-native,control-oracle --n 5 --scripted-limits 1"
```

The same with a real local model, which has to be able to call tools:

```bash
go run ./cmd/omni-bench run --tasks internal/benchharness/testdata/tasks --set fixture --harness omni-native --n 1 --model qwen3:4b --out /tmp/bench-local
```

On Terminal-Bench, from a checkout of the dataset at the pinned commit:

```bash
go run ./cmd/omni-bench run --tasks ../terminal-bench-2 --set tuning --only fix-git --harness omni-native --n 5 --model qwen3:4b --out /tmp/bench-tb2
```

Only a model on a loopback address can run, and it can't be a relay to a hosted one.
Hosted and paid models wait on a human-approved budget and the sandbox review.

## Pointing it at another model

The model behind a run comes from `Campaign.Backend`, which gives each run a URL, so
the runner doesn't care what's there. `--model-url` sets it, and the scripted model is
just another backend. `CheckLocalModel` is the one place that refuses anything else.

Using an online API means changing that check on purpose, once it's allowed. The key
would belong to this machine's side of the gate, and never in a container. Native
sessions can't take a hosted model until their sandbox review is done: pointing a
loopback backend at a relay to one is still a hosted model.
