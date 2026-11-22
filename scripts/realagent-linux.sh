#!/bin/sh
# BR-53 part 4: the real-agent harness (internal/testenv/realagent_test.go) in the
# Linux container that make test-linux uses, which has to be built already. It needs
# Linux arm64 builds of Claude Code and Codex in AGENTS, a folder this doesn't fill:
#
#   AGENTS/claude/package/claude                     (npm @anthropic-ai/claude-code-linux-arm64)
#   AGENTS/codex/codex-aarch64-unknown-linux-musl    (github.com/openai/codex releases)
#   AGENTS/socat/usr/bin/socat, AGENTS/socat/usr/lib/aarch64-linux-gnu/libwrap.so.0
#                                                    (Debian trixie socat and libwrap0, which
#                                                    Claude Code's Linux sandbox needs)
#
# The container has no network and runs as an ordinary user. It gets the source and
# the module cache read-only, AGENTS read-only, and a build cache of its own in
# GOCACHE_DIR. Nothing of the person's home goes in. Extra arguments go to go test,
# such as -run TestRealClaude.
#
#   AGENTS=/path/to/agents GOCACHE_DIR=/path/to/cache scripts/realagent-linux.sh
set -eu
: "${AGENTS:?set AGENTS to the folder with the Linux agents}"
: "${GOCACHE_DIR:?set GOCACHE_DIR to a folder for the build cache of the container}"
# Folders given relative to where this was run from stay so.
AGENTS=$(cd "$AGENTS" && pwd)
GOCACHE_DIR=$(cd "$GOCACHE_DIR" && pwd)
if [ -n "${OUT:-}" ]; then
	OUT=$(cd "$OUT" && pwd)
fi
# The source that goes in is this repository, whatever folder this was run from.
cd "$(dirname "$0")/.."
if [ ! -f go.mod ] || ! grep -q '^module github.com/ergonlabs-io/omni$' go.mod; then
	echo "realagent-linux: $(pwd) isn't the omni repository" >&2
	exit 2
fi
modcache=$(go env GOMODCACHE)
# OUT, if set, is where each test's logs are kept: the container's /tmp goes with it.
# It is put in front of go test's arguments, quoted, so a path with a space stays one.
if [ -n "${OUT:-}" ]; then
	out_mount="$OUT:/out"
else
	out_mount=""
fi
docker_run() {
	if [ -n "$out_mount" ]; then
		set -- -v "$out_mount" -e OMNI_REALAGENT_OUT=/out "$@"
	fi
	exec docker run --rm --init --network none --cap-drop ALL \
		--security-opt seccomp=unconfined --security-opt apparmor=unconfined --security-opt systempaths=unconfined \
		-v "$PWD":/src:ro -v "$modcache":/go/pkg/mod:ro -v "$AGENTS":/agents:ro -v "$GOCACHE_DIR":/gocache -w /src \
		-e GOFLAGS=-buildvcs=false -e GOPROXY=off -e GOTOOLCHAIN=local -e GOCACHE=/gocache \
		-e OMNI_REALAGENT=1 -e OMNI_REALAGENT_CODEX=1 \
		-e OMNI_REALAGENT_BIN_CLAUDE=/agents/claude/package/claude \
		-e OMNI_REALAGENT_BIN_CODEX=/agents/codex/codex-aarch64-unknown-linux-musl \
		-e OMNI_REALAGENT_PATH=/agents/socat/usr/bin -e OMNI_REALAGENT_LD_LIBRARY_PATH=/agents/socat/usr/lib/aarch64-linux-gnu \
		"$@"
}
docker_run omni-sandbox-test go test -tags realagent -count=1 -v -timeout=9m "$@" ./internal/testenv
