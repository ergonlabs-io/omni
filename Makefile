# omni

BIN     := omni
PKG     := ./cmd/omni
PREFIX  ?= /usr/local

# Only v* tags: the app's desktop-v* tags share this repository and are not
# versions of this binary.
VERSION ?= $(shell git describe --tags --match 'v[0-9]*' --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE    ?= $(shell date -u +%Y-%m-%d)

# Tags carry the v; the version omni reports and the release filenames do not.
# `omni --version` is something people parse, so it prints 0.1.0, not v0.1.0.
DIST_VERSION := $(patsubst v%,%,$(VERSION))

# A version string without a commit is useless for bug reports.
LDFLAGS := -s -w \
	-X main.version=$(DIST_VERSION) \
	-X main.commit=$(COMMIT) \
	-X main.date=$(DATE)

.PHONY: all bench-fixtures bench-scale bench-scale-linux browser-driver build check check-built-bundles check-bundles check-test-sleeps clean client-check desktop-check dist dist-bundles docs-build docs-dev document-engine fmt fmt-check gate install node-check notices relay relay-chart-check relay-image relay-image-archive release-smoke release-verify sample-dialog smoke test test-cover test-linux test-linux-gate test-linux-pkgs test-linux-quick test-live test-mcp-real test-race test-realagent test-changed test-sandbox test-sandbox-linux test-search vet

# The default ten minutes per package isn't enough on a machine that's busy, and a
# gate lost to it costs a full rerun. It's a flag rather than GOFLAGS because the
# Linux container sets GOFLAGS of its own.
TEST_TIMEOUT ?= 45m
# What runs the suite. CI sets GOTEST to go run ./scripts/retryfails, which reruns a
# failed test alone before failing the run; on a laptop a failure fails at once.
GOTEST ?= go test

all: check build

build:
	go build -ldflags "$(LDFLAGS)" -o bin/$(BIN) $(PKG)

# omni-relay, the self-hostable relay devices message each other through. A static
# binary, so the same one runs on a bare server or in the image below.
relay:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/omni-relay ./cmd/omni-relay

relay-image:
	docker build -f cmd/omni-relay/Dockerfile \
		--build-arg VERSION=$(DIST_VERSION) --build-arg COMMIT=$(COMMIT) --build-arg DATE=$(DATE) \
		-t omni-relay:$(DIST_VERSION) .

# The image a release publishes, for both Linux platforms in one OCI archive, so that
# what is checked is what is pushed. BUILDER names the buildx builder: Docker's own can
# write this only with its containerd image store on. No attestations are added, as the
# release's other files carry none.
RELAY_IMAGE ?= $(DIST)/omni-relay-image.tar
relay-image-archive:
	@mkdir -p "$(dir $(RELAY_IMAGE))"
	docker buildx build $(if $(BUILDER),--builder $(BUILDER)) -f cmd/omni-relay/Dockerfile \
		--platform linux/amd64,linux/arm64 --provenance=false --sbom=false \
		--build-arg VERSION=$(DIST_VERSION) --build-arg COMMIT=$(COMMIT) --build-arg DATE=$(DATE) \
		--output "type=oci,dest=$(RELAY_IMAGE)" .

# Offline validation; no cluster or chart dependencies needed.
relay-chart-check:
	helm lint deploy/helm/omni-relay
	helm template omni-relay deploy/helm/omni-relay >/dev/null
	@# An ingress makes every client one source unless the relay is told whom it carries.
	! helm template omni-relay deploy/helm/omni-relay --set ingress.enabled=true >/dev/null 2>&1
	! helm template omni-relay deploy/helm/omni-relay --set relay.clientIPHeader=X-Forwarded-For >/dev/null 2>&1
	! helm template omni-relay deploy/helm/omni-relay --set relay.clientIPHeader=X-Forwarded-For \
		--set 'relay.trustedProxies={10.42.0.0/16}' --set service.type=LoadBalancer >/dev/null 2>&1
	helm template omni-relay deploy/helm/omni-relay --set ingress.enabled=true \
		--set relay.clientIPHeader=X-Forwarded-For --set 'relay.trustedProxies={10.42.0.0/16}' \
		| grep -q -- '-trusted-proxies=10.42.0.0/16'

test:
	$(GOTEST) -timeout=$(TEST_TIMEOUT) ./...

# Shows the omni app's approval dialog at its largest, once, with fake text, for a
# person to look at on a Mac: the daemon's own words, at the most rows it shows.
# Nothing runs, whatever is chosen. Never part of check.
sample-dialog:
	OMNI_SAMPLE_DIALOG=1 GOPROXY=off go test -count=1 -v -run '^TestSampleDialog$$' ./internal/daemon/api

# The installed Claude Code (and, with OMNI_REALAGENT_CODEX=1, Codex) under omni,
# against a loopback scripted model, with fake homes and no sign-in. Never part of
# check: it needs the realagent tag and OMNI_REALAGENT=1. See internal/testenv/realagent_test.go.
test-realagent:
	OMNI_REALAGENT=1 GOPROXY=off go test -tags realagent -count=1 -v -timeout=20m -run 'TestReal' ./internal/testenv

# Needs make browser-driver output in dist/ and an installed Chrome.
test-live:
	OMNI_REQUIRE_BUNDLES=1 go test -count=1 -timeout=$(TEST_TIMEOUT) ./internal/mcp ./internal/mcp/firstparty/driver ./internal/skillrun ./internal/skillrec
	OMNI_REQUIRE_BUNDLES=1 go test -count=1 -timeout=$(TEST_TIMEOUT) -run 'TestTeachByDemonstrationEndToEnd|TestRecordedSkillRedTeam|TestRecordedSkillCasesAreNeverAWrongSuccess' ./internal/daemon

test-race:
	$(GOTEST) -race -timeout=$(TEST_TIMEOUT) ./...

test-cover:
	go test -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out | tail -1

vet:
	go vet ./...

fmt:
	gofmt -w .

fmt-check:
	@out=$$(git ls-files -z --cached --others --exclude-standard '*.go' | \
		xargs -0 sh -c 'for f; do [ ! -f "$$f" ] || gofmt -l "$$f"; done' sh); \
	if [ -n "$$out" ]; then echo "unformatted files:"; echo "$$out"; exit 1; fi

# Full pre-commit check.
check: fmt-check vet check-test-sleeps test test-search

# No time.Sleep in a test unless a "// sleep: reason" comment says why (scripts/checksleeps).
check-test-sleeps:
	@go run ./scripts/checksleeps

# What a branch changed against origin/main, and everything in the module that depends
# on it, under race, with the sandbox's escape tests and the root guards when they
# apply: the check a session runs before handing off. It prints each package and why
# it is in. TESTCHANGED_FLAGS=-n prints the set without running it.
test-changed:
	go run ./scripts/testchanged $(TESTCHANGED_FLAGS)

# The gate a change passes before it merges: every step of check, the client,
# the built bundles in dist/ against their pins, vet for Linux, the race runs, the
# live browser and document tests and the Linux container, each with a wall-clock
# limit. The steps are in scripts/gate.sh.
# GATE_OUT=dir keeps the logs there; GATE_STEPS="race-1 linux" runs only those,
# GATE_SKIP="linux" all but those. Without Docker running the Linux step is skipped
# and the summary says so.
gate:
	scripts/gate.sh

# The search tool's tests, once on each engine: omni's own with rg hidden from PATH, as
# on a machine without it, and rg itself. A skip fails, so does finding no tests, and
# so does a machine with no rg, because the second run and the parity test need it.
# The variable stays on this one package for the reason test-sandbox gives.
SEARCH_TESTS := Search|Redact|Clip
test-search:
	@command -v rg >/dev/null || { echo "test-search needs rg on PATH to compare the built-in search with"; exit 1; }
	@for engine in builtin rg; do \
		log=$$(mktemp); \
		OMNI_TEST_SEARCH=$$engine go test -v -count=1 -timeout=$(TEST_TIMEOUT) -run '$(SEARCH_TESTS)' ./internal/tools >"$$log" 2>&1; code=$$?; \
		grep -vE '^ *(=== [A-Z]+|--- PASS: |PASS$$)' "$$log"; \
		ran=$$(grep -cE '^ *--- (PASS|FAIL|SKIP): ' "$$log"); \
		skipped=$$(grep -cE '^ *--- SKIP: ' "$$log"); \
		rm -f "$$log"; \
		echo "search tests on $$engine: $$ran ran, $$skipped skipped"; \
		[ "$$code" = 0 ] && [ "$$ran" -gt 0 ] && [ "$$skipped" = 0 ] || exit 1; \
	done
	go test -count=1 -timeout=$(TEST_TIMEOUT) ./internal/tools/gosearch

# A Mac always has a sandbox to test, unless this is running inside another one.
# Either way that should stop the gate rather than quietly skip the escape tests.
ifeq ($(shell uname -s),Darwin)
check: test-sandbox
endif

# The escape tests alone, on this machine. A skip fails, and so does finding no
# tests at all: the suite proves nothing unless it ran. The variable stays on this
# one package because the config package reads OMNI_* as settings.
test-sandbox:
	@log=$$(mktemp); trap 'rm -f "$$log"' EXIT; \
	OMNI_REQUIRE_SANDBOX=1 go test -v -count=1 -timeout=$(TEST_TIMEOUT) ./internal/tools/sandbox >"$$log" 2>&1; code=$$?; \
	grep -vE '^ *(=== [A-Z]+|--- PASS: |PASS$$)' "$$log"; \
	ran=$$(grep -cE '^ *--- (PASS|FAIL|SKIP): ' "$$log"); \
	skipped=$$(grep -cE '^ *--- SKIP: ' "$$log"); \
	echo "sandbox tests: $$ran ran, $$skipped skipped"; \
	[ "$$code" = 0 ] && [ "$$ran" -gt 0 ] && [ "$$skipped" = 0 ]

# The same on Linux with real bubblewrap, from any machine with Docker. The
# container is thrown away, runs as an ordinary user, and gets a read-only copy
# of the source and the module cache, no network and no credentials. bwrap needs
# the three --security-opt flags to make its namespaces inside a container. --init
# puts a real PID 1 under the tests, as a machine has: without one nothing reaps
# what a killed command leaves behind, and a zombie looks like a survivor.
# LINUX_NAME names the container, so the gate can docker kill it on a timeout.
LINUX_RUN = docker build -q -t omni-sandbox-test - < internal/tools/sandbox/testdata/linux.Dockerfile && \
	docker run --rm --init $(if $(LINUX_NAME),--name $(LINUX_NAME)) --network none --cap-drop ALL \
	--security-opt seccomp=unconfined --security-opt apparmor=unconfined --security-opt systempaths=unconfined \
	-v "$$PWD":/src:ro -v "$$(go env GOMODCACHE)":/go/pkg/mod:ro -w /src \
	-e GOFLAGS=-buildvcs=false -e GOPROXY=off -e GOTOOLCHAIN=local \
	omni-sandbox-test

test-sandbox-linux:
	$(LINUX_RUN) make test-sandbox

# The whole suite in that container, and the escape tests with no skips allowed.
# It needs Docker and minutes, so it's a gate of its own rather than part of
# `check`. test-linux-quick is the packages that most often differ on Linux.
test-linux:
	$(LINUX_RUN) make test-linux-pkgs test-sandbox

test-linux-quick:
	$(LINUX_RUN) make test-linux-pkgs LINUX_PKGS="./internal/daemon ./internal/daemon/api ./internal/loop ./internal/launcher"

# The gate's Linux packages: the ones with the most Linux-only paths (the sandbox's
# escape tests have a target of their own).
GATE_LINUX_PKGS ?= ./internal/skillrec/... ./internal/skillrun/... ./internal/mcp/... ./internal/daemon/... ./cmd/omni/... ./internal/profile/...
test-linux-gate:
	$(LINUX_RUN) make test-linux-pkgs LINUX_PKGS="$(GATE_LINUX_PKGS)"

# What those run in the container. Outside the sandbox package a test skips when
# there's no sandbox, and the variable that stops that can't go across packages
# (see test-sandbox), so this looks for those skips in the log instead. Other
# skips are fine: they're about things like case-insensitive disks.
LINUX_PKGS ?= ./...
test-linux-pkgs:
	@log=$$(mktemp); trap 'rm -f "$$log"' EXIT; \
	go test -v -count=1 -p 4 -timeout=$(TEST_TIMEOUT) $$(go list $(LINUX_PKGS) | grep -v '/internal/tools/sandbox$$') >"$$log" 2>&1; code=$$?; \
	grep -vE '^ *(=== [A-Z]+|--- (PASS|SKIP): |PASS$$)' "$$log"; \
	ran=$$(grep -cE '^ *--- (PASS|FAIL): ' "$$log"); \
	unsandboxed=$$(grep -cE 'sandbox unavailable|no sandbox here' "$$log"); \
	echo "linux tests: $$ran ran, $$unsandboxed without a sandbox"; \
	[ "$$code" = 0 ] && [ "$$ran" -gt 0 ] && [ "$$unsandboxed" = 0 ]

# Real MCP servers, at the versions locked in internal/mcp/testdata/real, and the
# official conformance suite. It downloads them, so it's no part of `check`. What it
# downloads goes in a new directory and only runs in omni's sandbox. Results go to
# mcp-real-results.md there, and the directory is removed by hand.
test-mcp-real:
	@dir=$$(mktemp -d)/packages; \
	internal/mcp/testdata/real/install.sh "$$dir" >/dev/null && \
	echo "packages: $$dir" && \
	OMNI_REQUIRE_SANDBOX=1 OMNI_MCP_REAL_DIR="$$dir" OMNI_MCP_REAL_RESULTS="$$dir/../mcp-real-results.md" \
		go test -tags mcpreal -run 'TestReal' -count=1 -timeout 30m ./internal/mcp

# `omni <agent> 2>/dev/null` must be byte-clean on stdout, and
# omni must never print a banner. Guard it in the build, not just in review.
# NPM_CI_FLAGS=--offline installs from npm's cache alone, as the gate does.
NPM_CI_FLAGS ?=
client-check: node-check
	cd clients/ts && PATH="$$(dirname "$(NODE)"):$$PATH" npm ci $(NPM_CI_FLAGS) && \
		PATH="$$(dirname "$(NODE)"):$$PATH" npm run check

# The desktop app's checks, desktop/'s npm run ci: typecheck, unit tests and build, then
# the typed client's contract against a daemon built from this tree, on a scratch home
# with a fake model on loopback. The app is built on clients/ts, so that is built first.
# macOS only, like the app. The gate runs it when desktop/ or clients/ts changed.
# Electron 45 runs no install script, so npm ci leaves it without its app: install.js
# fetches it, from electron's download cache when there is one.
desktop-check: node-check
	cd clients/ts && PATH="$$(dirname "$(NODE)"):$$PATH" npm ci $(NPM_CI_FLAGS) && \
		PATH="$$(dirname "$(NODE)"):$$PATH" npm run -s build
	cd desktop && PATH="$$(dirname "$(NODE)"):$$PATH" npm ci $(NPM_CI_FLAGS) && \
		PATH="$$(dirname "$(NODE)"):$$PATH" node node_modules/electron/install.js && \
		PATH="$$(dirname "$(NODE)"):$$PATH" npm run ci

# The Node the client check runs on, and npm's scripts with it: its folder goes first
# on PATH for them. It is whichever node is first on PATH unless NODE=path says
# otherwise, so node-check makes sure a change to PATH can't swap it unnoticed.
NODE ?= $(shell command -v node)
NODE_PINS := internal/mcp/firstparty/driver/pins.json

# NODE runs the major version of the Node pins.json pins for the bundles. Only the
# major has to match, not the exact version: Node keeps a major's APIs stable, which
# is what the client check and its tests depend on, CI's setup-node asks for the
# major alone, and the exact pin moves with every security release (the bundles'
# own Node, which the live tests run, is checked against it byte for byte). A
# different major, such as the 23 Homebrew puts ahead of an nvm 19 on PATH, fails.
node-check:
	@node="$(NODE)"; \
	if [ -z "$$node" ] || [ ! -x "$$node" ]; then \
		echo "node-check: no Node at '$$node': put a Node of the major version $(NODE_PINS) pins first on PATH, or set NODE=/path/to/node" >&2; exit 1; \
	fi; \
	want=$$("$$node" -p 'require("./$(NODE_PINS)").node.version') || exit 1; \
	have=$$("$$node" -p 'process.versions.node') || exit 1; \
	if [ "$${have%%.*}" != "$${want%%.*}" ]; then \
		echo "node-check: $$node is Node v$$have, and $(NODE_PINS) pins Node v$$want: the major version must match. Put Node $${want%%.*} first on PATH, or set NODE=/path/to/node" >&2; exit 1; \
	fi; \
	echo "node-check: $$node is Node v$$have (pinned v$$want)"

smoke: build
	@test "$$(./bin/$(BIN) 2>/dev/null | wc -c | tr -d ' ')" = "0" \
		|| { echo "FAIL: omni wrote to stdout with no args"; exit 1; }
	@./bin/$(BIN) --version >/dev/null || { echo "FAIL: --version"; exit 1; }
	@./bin/$(BIN) --help    >/dev/null || { echo "FAIL: --help"; exit 1; }
	@echo "smoke ok"

# Measure the session log against its scale targets, on this machine's disk, and
# flag anything over 20% worse than the checked-in baseline for this platform. Not
# part of `check`: it writes gigabytes and takes many minutes.
# Everything it writes is under a temporary directory it removes afterwards.
# Pass more with BENCH_SCALE_ARGS, such as `-scale 0.01` for a quick pass, or
# `-scale 10` to look for limits well past the targets.
BENCH_SCALE_ARGS ?=
bench-scale: build
	go run ./internal/daemon/benchscale -omni bin/$(BIN) \
		-baseline internal/daemon/benchscale/baseline/$$(go env GOOS).json $(BENCH_SCALE_ARGS)

# The same in a Linux container, on the container's own ext4 disk rather than a
# bind mount, which would measure the file sharing between host and container.
bench-scale-linux:
	docker run --rm -v "$$PWD":/src -w /src -e GOTOOLCHAIN=auto golang:1.26 \
		sh -c 'go build -buildvcs=false -o /tmp/omni ./cmd/omni && go run -buildvcs=false ./internal/daemon/benchscale -omni /tmp/omni \
		-baseline internal/daemon/benchscale/baseline/linux.json $(BENCH_SCALE_ARGS)'

# Run the harness benchmark's whole path on the tasks in this repo: real
# containers, the real daemon and sandbox, and a script standing in for a model.
# Needs Docker but no model, and spends nothing. Not part of `check`.
# See internal/benchharness/README.md for real runs.
BENCH_OUT ?= $(shell mktemp -d -t omni-bench)
BENCH_FIXTURE_ARGS ?= --harness omni-native,control-oracle --n 1
bench-fixtures:
	go run ./cmd/omni-bench run --tasks internal/benchharness/testdata/tasks --set fixture \
		--scripted-oracle --model scripted-model --out $(BENCH_OUT) $(BENCH_FIXTURE_ARGS)

install: build
	install -d $(PREFIX)/bin
	install -m 0755 bin/$(BIN) $(PREFIX)/bin/$(BIN)

# Release artifacts. install.sh downloads exactly these names, so the two
# must change together: omni_<version>_<os>_<arch>.tar.gz containing `omni`,
# LICENSE (omni's own) and THIRD_PARTY_NOTICES.md (the notices of what is compiled
# into the binary), which must both travel with it, plus a checksums.txt the
# installer verifies against. omni-relay ships separately with its own notices.
PLATFORMS := darwin/amd64 darwin/arm64 linux/amd64 linux/arm64

# Where a release's files are put. DIST=dir builds somewhere else and removes
# nothing there; release-verify refuses archives another version left behind.
# What goes into an archive is put together in $(DIST)/stage (the relay's in
# stage/relay), which isn't published.
DIST ?= dist

# The notices a release archive carries: THIRD_PARTY_NOTICES.md, then Go's licence
# and those of every module compiled into omni on any release platform. It fails
# when a module has no licence text. Offline once the module cache is filled.
# The relay gets only Go and its compiled modules, without omni's base file.
notices:
	@mkdir -p "$(DIST)/stage/relay"
	go run ./scripts/notices -platforms "$(PLATFORMS)" -base THIRD_PARTY_NOTICES.md \
		-out "$(DIST)/stage/THIRD_PARTY_NOTICES.md" $(PKG)
	go run ./scripts/notices -platforms "$(PLATFORMS)" \
		-out "$(DIST)/stage/relay/THIRD_PARTY_NOTICES.md" ./cmd/omni-relay

dist:
	@[ "$(DIST)" != dist ] || rm -rf dist
	@$(MAKE) --no-print-directory notices
	@cp LICENSE "$(DIST)/stage/LICENSE"
	@cp LICENSE "$(DIST)/stage/relay/LICENSE"
	@for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; \
		echo "  $$os/$$arch"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch \
			go build -trimpath -ldflags "$(LDFLAGS)" -o "$(DIST)/stage/$(BIN)" $(PKG) || exit 1; \
		COPYFILE_DISABLE=1 tar -czf "$(DIST)/$(BIN)_$(DIST_VERSION)_$${os}_$${arch}.tar.gz" \
			-C "$(DIST)/stage" $(BIN) LICENSE THIRD_PARTY_NOTICES.md || exit 1; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch \
			go build -trimpath -ldflags "$(LDFLAGS)" -o "$(DIST)/stage/relay/omni-relay" ./cmd/omni-relay || exit 1; \
		COPYFILE_DISABLE=1 tar -czf "$(DIST)/omni-relay_$(DIST_VERSION)_$${os}_$${arch}.tar.gz" \
			-C "$(DIST)/stage/relay" omni-relay LICENSE THIRD_PARTY_NOTICES.md || exit 1; \
	done
	@scripts/release/checksums.sh "$(DIST)"
	@echo "dist ok -> $(DIST)/ (version $(DIST_VERSION))"

# What a release has to pass before it goes out, on the files in DIST after dist
# and dist-bundles: release-verify checks the archives, checksums and pinned
# bundles, release-smoke that install.sh installs them on this machine.
release-verify:
	scripts/release/verify.sh "$(DIST)" "$(DIST_VERSION)"
	@$(MAKE) --no-print-directory check-bundles

release-smoke:
	scripts/release/smoke.sh "$(DIST)" "$(DIST_VERSION)"

# The browser driver bundle, one per platform, from the pins and lockfile in
# internal/mcp/firstparty/driver. It needs the network and never runs npm. It fails
# if what it built isn't what pins.json pins; PINS=write records it instead, which is
# how a pin changes. See internal/mcp/firstparty/driver/README.md. PLATFORM=darwin-arm64
# (say) builds that platform's only.
browser-driver:
	go run ./internal/mcp/firstparty/driver/cmd/browserbundle -out dist/browser-driver $(if $(PLATFORM),-platform $(PLATFORM)) $(if $(filter write,$(PINS)),-write)

# The document engines use the same builder and Node pin, with independent npm pins.
document-engine:
	go run ./internal/mcp/firstparty/driver/cmd/browserbundle -bundle document-engine -out dist/document-engine $(if $(PLATFORM),-platform $(PLATFORM)) $(if $(filter write,$(PINS)),-write)

# Both bundles' archives, and the Node runtime's they run on, for every release
# platform, beside make dist's tarballs and
# in its checksums.txt, which is what a release carries: omni setup fetches them by
# these names, and the desktop app packages its architecture's. Run it after make
# dist, which empties dist/. The builder fails on any byte that isn't what pins.json
# pins, and check-bundles checks the copies against the pins again.
BUNDLES := document-engine browser-driver

dist-bundles:
	@$(MAKE) --no-print-directory document-engine PLATFORM= PINS=
	@$(MAKE) --no-print-directory browser-driver PLATFORM= PINS=
	@for k in $(BUNDLES); do for p in $(PLATFORMS); do \
		f=$$k-$${p%/*}-$${p#*/}.tar.gz; cp dist/$$k/$$f "$(DIST)/$$f" || exit 1; \
	done; done
	@# Both builds make the same Node runtime, each checked against the pins.
	@for p in $(PLATFORMS); do \
		f=node-runtime-$${p%/*}-$${p#*/}.tar.gz; cp dist/browser-driver/$$f "$(DIST)/$$f" || exit 1; \
	done
	@scripts/release/checksums.sh "$(DIST)"
	@$(MAKE) --no-print-directory check-bundles
	@echo "dist-bundles ok -> $(DIST)/"

# Every bundle archive for a release platform in dist is, byte for byte, the one
# pins.json pins, and checksums.txt agrees.
check-bundles:
	go run ./internal/mcp/firstparty/bundles/cmd/checkbundles "$(DIST)"

# The archives make browser-driver and make document-engine left under dist/, and
# the Node runtime beside each, are for every release platform byte for byte the
# ones pins.json pins. Unlike check-bundles it needs no make dist or checksums.txt,
# so the gate runs it on a checkout's own dist/, to catch a bundle built before its
# pins last changed. No network.
check-built-bundles:
	go run ./internal/mcp/firstparty/bundles/cmd/checkbundles -built dist

# --------------------------------------------------------------- docs site --
# The Astro + Starlight site at docs/site/. `npm install` is not run by these
# targets -- run it once yourself (or let `npm run` fail loudly) so a docs
# edit doesn't pay a dependency-install tax on every invocation.

docs-dev:
	cd docs/site && npm run dev

docs-build:
	cd docs/site && npm run build

clean:
	rm -rf bin dist coverage.out
