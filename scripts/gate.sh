#!/usr/bin/env bash
# The full gate a change passes before it merges, as `make gate` runs it. The
# steps are the table below and nothing else: each has a wall-clock limit, runs
# whether or not an earlier one failed, and writes its log to $GATE_OUT/<step>.log.
# The summary, with each step's time, is $GATE_OUT/summary.
#
# Nothing here downloads: Go runs with GOPROXY=off and npm with --offline. The
# Linux step needs Docker running and the omni-sandbox-test image's layers cached.
# GATE_STEPS="race-1 linux" runs only those steps, and the summary calls that a
# partial gate. GATE_SKIP="linux" runs all but those, and the summary names them.
# The gate never starts Docker: with Docker down the Linux step fails, unless
# GATE_SKIP names it. The client step runs on the node first on PATH, or NODE=path,
# and fails unless its major version is the one pinned for the bundles. The bundles
# step checks dist/'s built bundles against their pins, and is skipped, as the
# summary says, in a checkout that has no dist/browser-driver. The desktop step runs
# the app's checks (make desktop-check) when desktop/ or clients/ts differ from
# origin/main, and is skipped, as the summary says, when neither does; GATE_DESKTOP=1
# runs it anyway.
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
# them builds differently under race (only internal/docs and internal/tools have race
# build tags, and neither is here), so a race run runs every test a plain run would. Everything
# else runs once without race.
RACE_PKGS=${RACE_PKGS:-./internal/config/... ./internal/daemon/... ./internal/event/... ./internal/project/... ./internal/acp/... ./internal/projectlink/... ./internal/peerproto/... ./internal/policy/... ./internal/skillgen/... ./internal/skillrec/... ./internal/skillrun/... ./internal/skillstore/... ./internal/mocksites/... ./internal/benchharness/... ./internal/loop/... ./internal/profile/... ./internal/proxy/... ./internal/provider/... ./internal/relay/... ./internal/tools/sandbox/... ./cmd/omni/... ./cmd/omni-bench/... ./internal/testenv/... ./internal/practicesite/... ./internal/ledger/...}

# The live tests drive Chrome with the bundles in dist/ and skip without them;
# OMNI_REQUIRE_BUNDLES=1 makes that skip a failure. It goes only to the packages
# that read it, because the config package takes any other OMNI_ variable as a
# setting. LIVE_PLAIN are in the plain run, LIVE_RACE in the race runs, and
# LIVE_DAEMON are the daemon's live tests, run apart from the rest of the daemon.
LIVE_PLAIN="./internal/mcp ./internal/mcp/firstparty/driver ./internal/docs/..."
LIVE_RACE="./internal/skillrun/... ./internal/skillrec/..."
LIVE_DAEMON='TestTeachByDemonstrationEndToEnd|TestRecordedSkillRedTeam|TestRecordedSkillCasesAreNeverAWrongSuccess'

# has_tests fails, naming them, if any of the tests in a |-separated list isn't
# in the package, so a renamed test can't drop out of a -run list unnoticed.
# Usage: has_tests "A|B" package [go test flags].
has_tests() {
	local want=$1 pkg=$2 have missing
	shift 2
	have=$(go test "$@" -list . "$pkg") || return 1
	missing=$(tr '|' '\n' <<<"$want" | grep -vxF -f <(grep -E '^(Test|Example|Fuzz)' <<<"$have"))
	if [ -n "$missing" ]; then
		echo "gate: no such test in $pkg: $missing" >&2
		return 1
	fi
}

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
	local n=$1 pkg=$2 names re i p pids=() code=0 listflags=() f
	shift 2
	for f in "$@"; do [ "$f" = -json ] || listflags+=("$f"); done # -list prints names, not events
	names=$(go test "${listflags[@]}" -list . "$pkg" | grep -E '^(Test|Example|Fuzz)') || return 1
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
	has_tests "$LIVE_DAEMON" ./internal/daemon $flags || return 1
	flags="$flags ${GATE_GOFLAGS:-}"
	together \
		"OMNI_REQUIRE_BUNDLES=1 go test $flags -p 2 $LIVE_RACE &&
		OMNI_REQUIRE_BUNDLES=1 go test $flags -run '^($LIVE_DAEMON)\$' ./internal/daemon" \
		"sharded $SHARDS ./cmd/omni $flags" \
		"SHARD_SKIP='$LIVE_DAEMON' sharded 2 ./internal/daemon $flags" \
		"sharded 2 ./internal/daemon/api $flags" \
		"sharded 2 ./internal/loop $flags" \
		"sharded 2 ./internal/peerproto $flags" \
		"go test $flags -p 3 ./internal/tools/sandbox ./internal/testenv ./internal/benchharness" \
		"go test $flags -p 3 $(minus "$RACE_PKGS" "$LIVE_RACE ./cmd/omni ./internal/daemon ./internal/daemon/api ./internal/loop ./internal/peerproto ./internal/tools/sandbox ./internal/testenv ./internal/benchharness" | tr '\n' ' ')"
}

# The document worker is this test binary, so under race the worker is race-built
# too, compiles the PDF engine about ten times slower, and a race run of the whole
# package takes over 20 minutes; the plain run already covers those tests. Race
# runs on the Go side that has goroutines of its own: the wire, the PDF wrapper,
# and the memory budget and shared stage.
DOCS_RACE_TESTS='TestTheBudgetHandsOutNoMoreThanItHas|TestTheBudgetIsFirstComeFirstServed|TestACallLargerThanTheBudgetRunsAlone|TestAWaitingCallIsCancelledOrTurnedAway|TestSharedStageServesConcurrentClientsOnce|TestClientWithoutAStageStagesItsOwn|TestRemoveStaleKeepsOnlyLiveOwners'
step_docs_race() {
	local flags="-race -count=1 -timeout=$TEST_TIMEOUT"
	has_tests "$DOCS_RACE_TESTS" ./internal/docs $flags || return 1
	together \
		"go test $flags -short ./internal/docs/docwire ./internal/docs/pdfium" \
		"OMNI_REQUIRE_BUNDLES=1 go test $flags -run '^($DOCS_RACE_TESTS)\$' ./internal/docs"
}

export -f has_tests minus together sharded step_test step_race step_docs_race
export GATE_GOFLAGS DOCS_RACE_TESTS SHARDS TEST_TIMEOUT RACE_PKGS LIVE_PLAIN LIVE_RACE LIVE_DAEMON

# The Linux step's container has this name, so a timeout or an interrupt can stop
# it: killing the docker client leaves the container running.
GATE_CONTAINER=omni-gate-$$

# name | limit in minutes | command. The limit is on the whole step, the build
# included, which go test's -timeout is not: that bounds a test binary only once
# it has started.
steps=(
	"fmt-vet|10|make fmt-check vet check-test-sleeps"
	"vet-linux|10|GOOS=linux go vet ./..."
	"client|10|make client-check NPM_CI_FLAGS='--offline --no-audit --no-fund'"
	"desktop|20|make desktop-check NPM_CI_FLAGS='--offline --no-audit --no-fund'"
	"bundles|5|make check-built-bundles"
	"test|30|step_test"
	"race-1|30|step_race"
	"race-2|30|step_race"
	"docs-race|10|step_docs_race"
	"linux|25|make -k test-linux-gate test-sandbox-linux LINUX_NAME=$GATE_CONTAINER"
)

# desktop_changed says whether desktop/ or clients/ts differ from where this branch
# left origin/main: committed, staged, unstaged or untracked. It says yes when there
# is no origin/main to tell.
desktop_changed() {
	local base
	base=$(git merge-base HEAD refs/remotes/origin/main 2>/dev/null) || return 0
	[ -n "$(git diff --name-only "$base" -- :/desktop :/clients/ts)" ] ||
		[ -n "$(git ls-files --others --exclude-standard -- :/desktop :/clients/ts)" ]
}

# tree lists a process and all its descendants. The document tests' workers, for
# one, start process groups of their own, so killing the step's group misses them.
tree() {
	local c
	echo "$1"
	for c in $(pgrep -P "$1"); do tree "$c"; done
}

# stop sends a signal to the step's process group and to every process under it
# that is still running, and kills the Linux step's container.
stop() {
	local sig=$1 pid=$2 pids
	pids=$(tree "$pid")
	kill "-$sig" -- "-$pid" 2>/dev/null
	kill "-$sig" $pids 2>/dev/null
	if [ "$sig" != QUIT ]; then
		docker kill "$GATE_CONTAINER" >/dev/null 2>&1
	fi
	echo "$pids"
}

# run_limited runs a command in its own process group and, past the limit, sends
# its processes SIGQUIT, so Go programs print where they were, then SIGKILL. The
# processes are listed before the first signal, while they still have their
# parents, and the list gets SIGKILL too. The watchdog looks every 5 seconds, so it
# ends soon after the step does.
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
		first=$(stop QUIT "$pid")
		sleep 20
		stop KILL "$pid" >/dev/null
		kill -KILL $first 2>/dev/null
	) &
	local dog=$!
	wait "$pid"
	local code=$?
	current=
	wait "$dog" 2>/dev/null
	return $code
}
# The step has its own process group, so an interrupt doesn't reach it on its own.
trap '[ -n "$current" ] && stop TERM "$current" >/dev/null; exit 130' INT TERM

failed=0
ran=
skipped=
start=$(date +%s)
printf '%s gate at %s, logs in %s\n' "$(date +%T)" "$(git rev-parse --short HEAD)" "$out" | tee "$out/summary"
for s in "${steps[@]}"; do
	IFS='|' read -r name limit cmd <<<"$s"
	if [ -n "${GATE_STEPS:-}" ] && [[ " $GATE_STEPS " != *" $name "* ]]; then
		continue
	fi
	if [[ " ${GATE_SKIP:-} " == *" $name "* ]]; then
		printf '%s %-15s SKIPPED   (GATE_SKIP)\n' "$(date +%T)" "$name" | tee -a "$out/summary"
		skipped="$skipped $name"
		continue
	fi
	# The bundles step checks the archives the bundle builds left in dist/ against
	# the pins, so a checkout that has none has nothing for it to check. The summary
	# says so, and so does the verdict, rather than passing a check that ran on nothing.
	if [ "$name" = bundles ] && [ ! -d dist/browser-driver ]; then
		printf '%s %-15s SKIPPED   (no dist/browser-driver; make browser-driver and make document-engine build it)\n' "$(date +%T)" "$name" | tee -a "$out/summary"
		skipped="$skipped $name"
		continue
	fi
	# The app's checks build and run Electron's side of the protocol, which only a change
	# to the app or to the client it is built on can break: the client carries the
	# protocol's generated types. Without an origin/main to compare with, it runs.
	if [ "$name" = desktop ] && [ -z "${GATE_DESKTOP:-}" ] && ! desktop_changed; then
		printf '%s %-15s SKIPPED   (desktop/ and clients/ts unchanged from origin/main; GATE_DESKTOP=1 runs it)\n' "$(date +%T)" "$name" | tee -a "$out/summary"
		skipped="$skipped $name"
		continue
	fi
	ran="$ran $name"
	if [ "$name" = linux ] && ! docker info >/dev/null 2>&1; then
		printf '%s %-15s FAIL      (Docker isn'"'"'t running; GATE_SKIP=linux skips this step)\n' "$(date +%T)" "$name" | tee -a "$out/summary"
		failed=1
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
[ -z "${GATE_STEPS:-}" ] || verdict="partial gate passed (steps:$ran)"
[ -z "$skipped" ] || verdict="$verdict; skipped:$skipped"
[ $failed = 0 ] || verdict=FAILED
printf '%s total %ds, %s\n' "$(date +%T)" $(($(date +%s) - start)) "$verdict" | tee -a "$out/summary"
exit $failed
