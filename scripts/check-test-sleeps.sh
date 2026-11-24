#!/bin/sh
# Fails on a time.Sleep in a _test.go file that has no reason marker.
#
# A sleep guesses at timing: under race or a busy machine it flakes, and when it
# doesn't it wastes time. Wait on the event instead (a channel, the event stream, a
# hook such as "armed" or "drained"), or on a fake clock. When the sleep IS the test
# (a slow peer, a timeout under test), keep it and say why, in a comment on the same
# line or on the line above:
#
#	time.Sleep(50 * time.Millisecond) // sleep: a slow peer is what this test sends
#
#	// sleep: the child must outlive the 10 ms lease under test
#	time.Sleep(50 * time.Millisecond)
set -eu
cd "$(dirname "$0")/.."
git ls-files -z --cached --others --exclude-standard '*_test.go' | xargs -0 awk '
	FNR == 1 { prev = "" }
	{
		code = $0
		sub(/\/\/.*/, "", code)
		if (code ~ /time\.Sleep\(/ && $0 !~ /\/\/ *sleep:/ && prev !~ /^[ \t]*\/\/ *sleep:/) {
			printf "%s:%d: %s\n", FILENAME, FNR, $0
			bad++
		}
		prev = $0
	}
	END {
		if (bad) {
			print bad " time.Sleep call(s) in tests without a reason."
			print "Wait on an event or a fake clock; if the sleep is the point of the test, add a comment \"// sleep: <why>\" on that line or the one above."
			exit 1
		}
	}'
