#!/bin/sh
# BR-53 part 4: the real-agent harness (internal/testenv/realagent_test.go) in the
# Linux container that make test-linux uses, which has to be built already. It needs
# Linux arm64 builds of Claude Code and Codex in AGENTS, a folder this doesn't fill:
#
#   AGENTS/claude/package/claude                     (npm @anthropic-ai/claude-code-linux-arm64)
#   AGENTS/codex/codex-aarch64-unknown-linux-musl    (github.com/openai/codex releases)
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
modcache=$(go env GOMODCACHE)
exec docker run --rm --init --network none --cap-drop ALL \
	--security-opt seccomp=unconfined --security-opt apparmor=unconfined --security-opt systempaths=unconfined \
	-v "$PWD":/src:ro -v "$modcache":/go/pkg/mod:ro -v "$AGENTS":/agents:ro -v "$GOCACHE_DIR":/gocache -w /src \
	-e GOFLAGS=-buildvcs=false -e GOPROXY=off -e GOTOOLCHAIN=local -e GOCACHE=/gocache \
	-e OMNI_REALAGENT=1 -e OMNI_REALAGENT_CODEX=1 \
	-e OMNI_REALAGENT_BIN_CLAUDE=/agents/claude/package/claude \
	-e OMNI_REALAGENT_BIN_CODEX=/agents/codex/codex-aarch64-unknown-linux-musl \
	omni-sandbox-test go test -tags realagent -count=1 -v -timeout=9m "$@" ./internal/testenv
