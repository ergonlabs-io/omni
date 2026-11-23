#!/usr/bin/env bash
# The full gate a change passes before it merges, as `make gate` runs it. The
# steps are the table below and nothing else: each has a wall-clock limit, runs
# whether or not an earlier one failed, and writes its log to $GATE_OUT/<step>.log.
# The summary, with each step's time, is $GATE_OUT/summary.
#
# Nothing here downloads: Go runs with GOPROXY=off and npm with --offline. The
# Linux step needs Docker running and the omni-sandbox-test image's layers cached.
# GATE_STEPS="race-1 linux" runs only those steps; GATE_SKIP="linux" all but those.
# The Linux step is skipped, with a line saying so, when Docker isn't running; the
# gate never starts Docker. A skipped step doesn't fail the gate, and the summary's
# last line names it.
set -u

# A Mac that sleeps mid-gate stops every clock the tests and go test's -timeout go
# by, so a step can take hours of wall time while its timers see minutes (gate94's
# docs race step: 98 minutes, 90 of them with the lid closed). Keep it awake while
# the gate runs. Closing the lid on battery still sleeps it; the summary's times
# are wall time, so a step that long with no timeout is that.
if [ -z "${GATE_AWAKE:-}" ] && command -v caffeinate >/dev/null; then
	GATE_AWAKE=1 exec caffeinate -ims "$0" "$@"
fi

out=${GATE_OUT:-$(mktemp -d -t omni-gate)}
mkdir -p "$out"
export GOPROXY=off
TEST_TIMEOUT=${TEST_TIMEOUT:-30m}

# RACE_PKGS run under the race detector, twice, in place of a plain run: no test in
# them builds differently under race (only internal/docs has race build tags, and
# it isn't here), so a race run runs every test a plain run would. Everything
# else runs once without race.
RACE_PKGS=${RACE_PKGS:-./internal/config/... ./internal/daemon/... ./internal/event/... ./internal/project/... ./internal/acp/... ./internal/projectlink/... ./internal/peerproto/... ./internal/policy/... ./internal/skillgen/... ./internal/skillrec/... ./internal/skillrun/... ./internal/skillstore/... ./internal/mocksites/... ./internal/benchharness/... ./internal/loop/... ./internal/profile/... ./internal/proxy/... ./internal/provider/... ./internal/relay/... ./internal/tools/sandbox/... ./cmd/omni/... ./cmd/omni-bench/... ./internal/testenv/... ./internal/practicesite/... ./internal/ledger/...}

# The live tests drive Chrome with the bundles in dist/ and skip without them;
# OMNI_REQUIRE_BUNDLES=1 makes that skip a failure. It goes only to the packages
# that read it, because the config package takes any other OMNI_ variable as a
# setting. LIVE_PLAIN are in the plain run, LIVE_RACE in the race runs, and
# LIVE_DAEMON are the daemon's live tests, run apart from the rest of the daemon.
LIVE_PLAIN="./internal/mcp ./internal/mcp/firstparty/driver ./internal/docs/..."
LIVE_RACE="./internal/skillrun/... ./internal/skillrec/..."
LIVE_DAEMON='TestTeachByDemonstrationEndToEnd|TestRecordedSkillRedTeam|TestTeach00aCasesAreNeverAWrongSuccess'

# minus lists the packages of the first pattern list that aren't in the second.
minus() { comm -23 <(go list $1 | sort) <(go list $2 | sort); }

# together runs each argument as a command, side by side, and fails if any does.
together() {
	local pids=() c p code=0
	for c in "$@"; do
		bash -c "$c" &
		pids+=($!)
	done
	for p in "${pids[@]}"; do wait "$p" || code=1; done
	return $code
}

# sharded runs one package's tests in n go test processes side by side, each with
# every nth test by name. A package's tests run one at a time, so the slowest
# package alone would otherwise set how long its step takes. Each test still runs
# once, in a process of its own package's binary, as it would in one go test.
# Usage: [SHARD_SKIP=regexp] sharded n package [go test flags]. SHARD_SKIP leaves out
# the tests it matches, as -skip would; go test -list doesn't apply -skip.
sharded() {
	local n=$1 pkg=$2 names re i p pids=() code=0
	shift 2
	names=$(go test "$@" -list . "$pkg" | grep -E '^(Test|Example|Fuzz)') || return 1
	if [ -n "${SHARD_SKIP:-}" ]; then
		names=$(grep -vxE "$SHARD_SKIP" <<<"$names")
	fi
	for ((i = 0; i < n; i++)); do
		re=$(awk -v n="$n" -v i="$i" 'NR % n == i' <<<"$names" | paste -sd'|' -)
		[ -n "$re" ] || continue
		go test "$@" -run "^($re)\$" "$pkg" &
		pids+=($!)
	done
	for p in "${pids[@]}"; do wait "$p" || code=1; done
	return $code
}

# SHARDS is how many processes the slowest packages' tests are spread over.
SHARDS=${SHARDS:-3}

# The tests that run without race, and beside them the search tests on both
# engines and the sandbox's escape tests with no skips allowed (make check's
# test-search and test-sandbox): the docs shards leave cores idle at the end.
step_test() {
	together \
		"OMNI_REQUIRE_BUNDLES=1 sharded $SHARDS ./internal/docs -count=1 -timeout=$TEST_TIMEOUT" \
		"OMNI_REQUIRE_BUNDLES=1 go test -count=1 -p 2 -timeout=$TEST_TIMEOUT $(minus "$LIVE_PLAIN" ./internal/docs | tr '\n' ' ')" \
		"go test -count=1 -p 5 -timeout=$TEST_TIMEOUT $(minus ./... "$RACE_PKGS $LIVE_PLAIN" | tr '\n' ' ')" \
		"make -k test-search test-sandbox"
}

step_race() {
	local flags="-race -count=1 -timeout=$TEST_TIMEOUT"
	together \
		"OMNI_REQUIRE_BUNDLES=1 go test $flags -p 2 $LIVE_RACE &&
		OMNI_REQUIRE_BUNDLES=1 go test $flags -run '^($LIVE_DAEMON)\$' ./internal/daemon" \
		"sharded $SHARDS ./cmd/omni $flags" \
		"SHARD_SKIP='$LIVE_DAEMON' sharded 2 ./internal/daemon $flags" \
		"sharded 2 ./internal/daemon/api $flags" \
		"go test $flags -p 3 $(minus "$RACE_PKGS" "$LIVE_RACE ./cmd/omni ./internal/daemon ./internal/daemon/api" | tr '\n' ' ')"
}

# The document worker is this test binary, so under race the worker is race-built
# too, compiles the PDF engine about ten times slower, and a race run of the whole
# package takes over 20 minutes; the plain run already covers those tests. Race
# runs on the Go side that has goroutines of its own: the wire, the PDF wrapper,
# and the memory budget and shared stage.
DOCS_RACE_TESTS='TestTheBudgetHandsOutNoMoreThanItHas|TestTheBudgetIsFirstComeFirstServed|TestACallLargerThanTheBudgetRunsAlone|TestAWaitingCallIsCancelledOrTurnedAway|TestSharedStageServesConcurrentClientsOnce|TestClientWithoutAStageStagesItsOwn|TestRemoveStaleKeepsOnlyLiveOwners'
step_docs_race() {
	local flags="-race -count=1 -timeout=$TEST_TIMEOUT"
	together \
		"go test $flags -short ./internal/docs/docwire ./internal/docs/pdfium" \
		"OMNI_REQUIRE_BUNDLES=1 go test $flags -run '^($DOCS_RACE_TESTS)\$' ./internal/docs"
}

export -f minus together sharded step_test step_race step_docs_race
export DOCS_RACE_TESTS SHARDS TEST_TIMEOUT RACE_PKGS LIVE_PLAIN LIVE_RACE LIVE_DAEMON

# name | limit in minutes | command. The limit is on the whole step, the build
# included, which go test's -timeout is not: that bounds a test binary only once
# it has started.
steps=(
	"fmt-vet|10|make fmt-check vet"
	"vet-linux|10|GOOS=linux go vet ./..."
	"client|10|make client-check NPM_CI_FLAGS='--offline --no-audit --no-fund'"
	"test|30|step_test"
	"race-1|30|step_race"
	"race-2|30|step_race"
	"docs-race|10|step_docs_race"
	"linux|25|make test-linux-gate"
)

# run_limited runs a command in its own process group and, past the limit, sends
# the group SIGQUIT, so Go programs print where they were, then SIGKILL. The
# watchdog looks every 5 seconds, so it ends soon after the step does.
current=
run_limited() {
	local limit=$1 log=$2 cmd=$3
	set -m
	bash -c "$cmd" >"$log" 2>&1 &
	local pid=$!
	set +m
	current=$pid
	(
		for ((i = 0; i < limit * 12; i++)); do
			sleep 5
			kill -0 "$pid" 2>/dev/null || exit 0
		done
		echo "gate: step over its ${limit}m limit, stopped it" >"$log.timeout"
		kill -QUIT -- "-$pid" 2>/dev/null
		sleep 20
		kill -KILL -- "-$pid" 2>/dev/null
	) &
	local dog=$!
	wait "$pid"
	local code=$?
	current=
	wait "$dog" 2>/dev/null
	return $code
}
# The step has its own process group, so an interrupt doesn't reach it on its own.
trap '[ -n "$current" ] && kill -TERM -- "-$current" 2>/dev/null; exit 130' INT TERM

failed=0
skipped=
start=$(date +%s)
printf '%s gate at %s, logs in %s\n' "$(date +%T)" "$(git rev-parse --short HEAD)" "$out" | tee "$out/summary"
for s in "${steps[@]}"; do
	IFS='|' read -r name limit cmd <<<"$s"
	if [ -n "${GATE_STEPS:-}" ] && [[ " $GATE_STEPS " != *" $name "* ]]; then
		continue
	fi
	why=
	if [[ " ${GATE_SKIP:-} " == *" $name "* ]]; then
		why="GATE_SKIP"
	elif [ "$name" = linux ] && ! docker info >/dev/null 2>&1; then
		why="Docker isn't running"
	fi
	if [ -n "$why" ]; then
		printf '%s %-15s SKIPPED   (%s)\n' "$(date +%T)" "$name" "$why" | tee -a "$out/summary"
		skipped="$skipped $name"
		continue
	fi
	t0=$(date +%s)
	command rm -f "$out/$name.log.timeout"
	run_limited "$limit" "$out/$name.log" "$cmd"
	code=$?
	secs=$(($(date +%s) - t0))
	load=$(sysctl -n vm.loadavg 2>/dev/null || cut -d' ' -f1-3 /proc/loadavg)
	if [ -e "$out/$name.log.timeout" ]; then
		result="TIMEOUT"
	elif [ "$code" = 0 ]; then
		result="ok"
	else
		result="FAIL($code)"
	fi
	[ "$result" = ok ] || failed=1
	printf '%s %-15s %-9s %4ds  load %s\n' "$(date +%T)" "$name" "$result" "$secs" "$load" | tee -a "$out/summary"
done
verdict=passed
[ -z "$skipped" ] || verdict="passed, but these steps did not run:$skipped"
[ $failed = 0 ] || verdict=FAILED
printf '%s total %ds, %s\n' "$(date +%T)" $(($(date +%s) - start)) "$verdict" | tee -a "$out/summary"
exit $failed
