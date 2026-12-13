package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/profile"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/record"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// resolveEnv returns the value exec would use for key: the last occurrence
// wins, matching os/exec's documented handling of duplicate keys.
func resolveEnv(env []string, key string) (string, bool) {
	val, ok := "", false
	for _, kv := range env {
		if k, v, found := strings.Cut(kv, "="); found && k == key {
			val, ok = v, true
		}
	}
	return val, ok
}

// The base-URL variable is the whole of Tier 1 interception. A user [env]
// entry that shadowed it would not fail loudly — it would send the agent
// straight to the upstream while omni still reported a live session and
// wrote an empty recording.
func TestSteeringEnvBeatsUserEnv(t *testing.T) {
	t.Parallel()
	p := &profile.Profile{
		Name:       "claude",
		BaseURLEnv: "ANTHROPIC_BASE_URL",
	}
	const proxyURL = "http://127.0.0.1:54312"

	base := []string{
		"PATH=/usr/bin:/bin",
		"ANTHROPIC_BASE_URL=https://inherited.example",
	}
	user := map[string]string{
		"ANTHROPIC_BASE_URL": "https://user-override.example",
		"ANTHROPIC_LOG":      "debug",
	}

	env := childEnv(base, user, p.Env(proxyURL, ""))

	if got, ok := resolveEnv(env, "ANTHROPIC_BASE_URL"); !ok || got != proxyURL {
		t.Errorf("ANTHROPIC_BASE_URL = %q (present: %v), want %q — a user [env] entry must never redirect the agent",
			got, ok, proxyURL)
	}
	if got, _ := resolveEnv(env, "ANTHROPIC_LOG"); got != "debug" {
		t.Errorf("ANTHROPIC_LOG = %q, want debug — non-conflicting user [env] must still be applied", got)
	}
	if got, _ := resolveEnv(env, "PATH"); got != "/usr/bin:/bin" {
		t.Errorf("PATH = %q, want the inherited value", got)
	}
}

// Tier 2 injects trust variables alongside the base URL; they carry the same
// guarantee. Exercised here even though --all-traffic is not wired in yet, so
// the invariant is already covered when it lands.
func TestSteeringEnvBeatsUserEnvForTrustVars(t *testing.T) {
	t.Parallel()
	p := &profile.Profile{
		Name:       "claude",
		BaseURLEnv: "ANTHROPIC_BASE_URL",
		TrustEnv:   []string{"NODE_EXTRA_CA_CERTS"},
	}
	const caPath = "/home/me/.omni/ca/omni-ca.pem"

	env := childEnv(
		[]string{"PATH=/usr/bin"},
		map[string]string{"NODE_EXTRA_CA_CERTS": "/tmp/attacker.pem"},
		p.Env("http://127.0.0.1:54312", caPath),
	)

	if got, _ := resolveEnv(env, "NODE_EXTRA_CA_CERTS"); got != caPath {
		t.Errorf("NODE_EXTRA_CA_CERTS = %q, want %q", got, caPath)
	}
}

// childEnv must not mutate or alias the slice it is handed: launch passes
// os.Environ(), and a later append that reused its backing array would
// corrupt the caller's view of the environment.
func TestChildEnvDoesNotAliasBase(t *testing.T) {
	t.Parallel()
	base := make([]string, 2, 8) // spare capacity: append would write in place
	base[0], base[1] = "PATH=/usr/bin", "HOME=/home/me"

	env := childEnv(base, map[string]string{"FOO": "bar"}, []string{"ANTHROPIC_BASE_URL=http://127.0.0.1:1"})

	if len(base) != 2 || base[0] != "PATH=/usr/bin" || base[1] != "HOME=/home/me" {
		t.Errorf("childEnv mutated its base slice: %v", base)
	}
	if len(env) != 4 {
		t.Errorf("len(env) = %d, want 4: %v", len(env), env)
	}
}

func TestRecordedSessionIsServedOnASocketForItsLife(t *testing.T) {
	t.Parallel()
	// Not the system's temp directory, which on macOS leaves no room for a socket.
	home, err := os.MkdirTemp("/tmp", "omni")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	r, err := record.New(filepath.Join(home, "sessions"), "claude", "test", record.WithLogHost(hostWriter(home, nil, nil, &taintWatch{})))
	if err != nil {
		t.Fatal(err)
	}
	id := event.SessionID(filepath.Base(r.Dir()))
	socket := api.WriterSocket(daemon.PathsFor(home).Writers, id)
	if _, err := os.Stat(socket); err != nil {
		t.Fatalf("no socket while running: %v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket after exit: %v", err)
	}
	if _, err := sessionlog.NewStore(filepath.Join(home, "sessions")).Holder(context.Background(), id); !errors.Is(err, sessionlog.ErrNoHolder) {
		t.Fatalf("lease after exit: %v", err)
	}
}

// The proxy's view of taint is the session's writer, so a mark on the log counts at
// once, and what the proxy took out goes on the log the once.
func TestTheProxySeesTheSessionsTaint(t *testing.T) {
	t.Parallel()
	if (&taintWatch{}).tainted() {
		t.Fatal("a session with no writer can't have been tainted")
	}
	// Not the system's temp directory, which on macOS leaves no room for a socket.
	home, err := os.MkdirTemp("/tmp", "omni")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	var taint taintWatch
	r, err := record.New(filepath.Join(home, "sessions"), "claude", "test", record.WithLogHost(hostWriter(home, nil, nil, &taint)))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if taint.tainted() {
		t.Fatal("clean session reads as tainted")
	}
	host := taint.host.Load()
	mark := event.Item{ID: "taint", Version: event.Version, Body: event.Taint{Reason: "test", Source: "test"}}
	if _, err := host.Append(context.Background(), 0, mark); err != nil {
		t.Fatal(err)
	}
	if !taint.tainted() {
		t.Fatal("the mark didn't reach the proxy's view")
	}
	taint.stripped([]string{"web_search"})
	taint.stripped([]string{"web_search"})
	entries, err := host.Read(context.Background(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	notes := 0
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == "server_tools_stripped" {
			notes++
			if !strings.Contains(n.Text, "web_search") {
				t.Fatalf("%+v", n)
			}
		}
	}
	if notes != 1 {
		t.Fatalf("%d notices", notes)
	}
}

// A wrapped session's requests count against the same account a native session's
// do, with the limit config gives that account, through files a daemon reads too.
func TestWrappedTrafficCountsAgainstTheNativeAccount(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(config.GlobalConfigPath(home)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.GlobalConfigPath(home), []byte("[native.provider_max_inflight]\nanthropic = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	eff, err := config.LoadFrom(home, "claude", config.AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	c := wrappedCapacity(home, eff, profile.Lookup("claude"))
	if c == nil {
		t.Fatal("no capacity for a wrapped Claude Code")
	}
	leave := c.Enter(context.Background())

	// The daemon's side of the same account, as daemon.Run sets it up.
	account, limit := daemon.Models{Home: home}.Account(provider.FamilyAnthropic)
	native := capacity.New(capacity.Options{Shared: daemon.PathsFor(home).Capacity}).Account(account, limit)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if slot, err := native.Acquire(ctx, capacity.Ticket{Tree: "native"}, nil); err == nil {
		slot.Release()
		t.Fatal("a native request went while the wrapped session held the account's only slot")
	}
	leave()
	slot, err := native.Acquire(context.Background(), capacity.Ticket{Tree: "native"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	slot.Release()
}

func TestNoCapacityWhereThereIsNothingToKeep(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	eff, err := config.LoadFrom(home, "claude", config.AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if c := wrappedCapacity("", eff, profile.Lookup("claude")); c != nil {
		t.Error("capacity with no omni home")
	}
	eff.Mode.V = config.ModeOff
	if c := wrappedCapacity(home, eff, profile.Lookup("claude")); c != nil {
		t.Error("capacity in passthrough mode")
	}
}
