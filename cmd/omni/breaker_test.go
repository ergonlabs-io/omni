//go:build unix

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/breaker"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
)

// shortBreakerEnv shortens how long a trip stands before omni stops the agent, in
// the omni a test runs. Only the test binary reads it.
const shortBreakerEnv = "OMNI_TEST_BREAKER_STOP_AFTER"

func shortBreakerIfAsked() {
	if d, err := time.ParseDuration(os.Getenv(shortBreakerEnv)); err == nil {
		breakerStopAfter, breakerTick = d, 10*time.Millisecond
	}
}

// budgetHome is a wrapped home with [budget] added to its omni.conf.
func budgetHome(t *testing.T, home, budget string) {
	t.Helper()
	path := filepath.Join(home, "omni.conf")
	conf, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(conf, []byte("\n[budget]\n"+budget+"\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
}

// notices are a session's breaker notices, by code.
func notices(entries []event.Entry) map[string][]event.Notice {
	out := map[string][]event.Notice{}
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Breaker != nil {
			out[n.Code] = append(out[n.Code], n)
		}
	}
	return out
}

func TestATrippedWrappedAgentIsStoppedAndItsWorkKept(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	work := t.TempDir()
	// The fake agent's calls are 2 tokens each, so a third can't start under 3.
	r := startWrappedWith(t, home, work, "session_max_tokens = 3", []string{shortBreakerEnv + "=300ms"}, "--record")
	s := onlySession(t, home)
	r.call(0)
	r.call(1)
	r.call(2) // refused by omni, not the model

	select {
	case <-r.exited:
	case <-time.After(30 * time.Second):
		t.Fatalf("omni didn't stop the agent; stderr %q", r.stderr.String())
	}
	if got := r.calls.Load(); got != 2 {
		t.Errorf("%d calls reached the model", got)
	}
	if !strings.Contains(r.stderr.String(), "stopped claude: omni circuit breaker") {
		t.Errorf("stderr %q", r.stderr.String())
	}

	// The log says what tripped and that omni stopped the agent.
	startServe(t, home)
	waitUntil(t, "the daemon", func() bool { return daemon.Ready(home) })
	c := dialDaemon(t, home)
	defer c.Close()
	got := notices(readAll(t, c, s.ID))
	trip := got[event.NoticeBreakerTripped]
	if len(trip) != 1 || trip[0].Breaker.Cap != breaker.CapSessionTokens || trip[0].Breaker.Limit != 3 || *trip[0].Breaker.Value != 4 {
		t.Fatalf("trip notices %+v", got)
	}
	if len(got[event.NoticeBreakerStopped]) != 1 {
		t.Errorf("no stop notice: %+v", got)
	}

	// The recording has every call, the refused one too, and its summary.
	dir := filepath.Join(home, "sessions", string(s.ID))
	rows, err := ledger.FromRecording(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[2].Status != 400 {
		t.Errorf("rows %+v", rows)
	}
	if _, err := os.Stat(filepath.Join(dir, ledger.SummaryFile)); err != nil {
		t.Error(err)
	}
	// A wrapped session's caps were its process's: nothing is left to clear.
	if trips, _ := breaker.OpenStore(daemon.PathsFor(home).Breakers).Trips(); len(trips) != 0 {
		t.Errorf("trips left %+v", trips)
	}
	// Its spending is in the day, where native sessions' limits see it.
	if day, _ := breaker.OpenDay(daemon.PathsFor(home).Spend).Today(time.Now(), breaker.KindWrapped); day.Tokens != 4 {
		t.Errorf("day %+v", day)
	}
}

func TestAPersonClearsAWrappedTrip(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	r := startWrappedWith(t, home, t.TempDir(), "session_max_tokens = 3", []string{shortBreakerEnv + "=1h"})
	s := onlySession(t, home)
	r.call(0)
	r.call(1)
	r.call(2) // refused
	store := breaker.OpenStore(daemon.PathsFor(home).Breakers)
	var trips []breaker.Trip
	waitUntil(t, "the trip to be kept", func() bool { trips, _ = store.Trips(); return len(trips) == 1 })
	if trips[0].Session != string(s.ID) || trips[0].Kind != breaker.KindWrapped {
		t.Fatalf("trip %+v", trips[0])
	}

	var out bytes.Buffer
	c, _, ok := parseClear([]string{string(s.ID)[:8], "--allow", "10"})
	if !ok {
		t.Fatal("parse")
	}
	if err := clearTrip(store, c, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "cleared session_max_tokens") {
		t.Errorf("said %q", out.String())
	}
	waitUntil(t, "the trip to be lifted", func() bool { trips, _ = store.Trips(); return len(trips) == 0 })
	r.call(3)
	if got := r.calls.Load(); got != 3 {
		t.Errorf("%d calls reached the model", got)
	}
	cl := dialDaemon(t, home)
	defer cl.Close()
	var cleared []event.Notice
	waitUntil(t, "the clearance in the log", func() bool {
		cleared = notices(readAll(t, cl, s.ID))[event.NoticeBreakerCleared]
		return len(cleared) == 1
	})
	if b := cleared[0].Breaker; b.Allow == nil || *b.Allow != 10 || b.By == "" {
		t.Errorf("cleared %+v", b)
	}
	r.finish()
}

func TestABrokenBudgetStopsAWrappedLaunch(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	r := startWrappedWith(t, home, t.TempDir(), "session_max_minutes = 0", nil)
	select {
	case err := <-r.exited:
		if exitCode(t, err) != exitConfig || !strings.Contains(r.stderr.String(), "budget.session_max_minutes") {
			t.Errorf("exit %v, stderr %q", err, r.stderr.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("launched")
	}
}

func TestClearingNeedsATerminalAndOneAmount(t *testing.T) {
	for _, args := range [][]string{{"s"}, {"s", "--limit", "1", "--allow", "2"}, {"s", "--allow", "-1"}, {"--allow", "1"}, {"s", "--allow", "1", "--cap", "nope"}} {
		if _, _, ok := parseClear(args); ok {
			t.Errorf("%q parsed", args)
		}
	}
	home := t.TempDir()
	t.Setenv("OMNI_HOME", home)
	inv := &Invocation{Subcommand: "breaker", SubcommandArgs: []string{"clear", "s", "--allow", "1"}}
	if got := runBreaker(inv); got != exitUsage {
		t.Errorf("exit %d without a terminal", got)
	}
}

func TestClearingASessionWithNoTrip(t *testing.T) {
	t.Parallel()
	store := breaker.OpenStore(t.TempDir())
	c, _, _ := parseClear([]string{"ses_x", "--limit", "5"})
	if err := clearTrip(store, c, &bytes.Buffer{}); err == nil {
		t.Fatal("cleared nothing")
	}
	if got, _ := store.Clearances("ses_x"); len(got) != 0 {
		t.Errorf("kept %+v", got)
	}
	_ = context.Background
}

func TestChannelTripClearingUsesPersonOnlyCLI(t *testing.T) {
	home := socketHome(t)
	store := breaker.OpenStore(daemon.PathsFor(home).Breakers)
	id := breaker.ChannelID("fake-a", "fake-b")
	trip := breaker.Trip{Session: id, Kind: breaker.KindChannel, Cap: breaker.CapChannelMessages, Unit: breaker.UnitMessages, Limit: 2, At: time.Now()}
	if err := store.Trip(trip); err != nil {
		t.Fatal(err)
	}
	// Even a channel's trip cannot be cleared from piped agent input.
	pipe, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer pipe.Close()
	old := os.Stdin
	os.Stdin = pipe
	defer func() { os.Stdin = old }()
	inv := &Invocation{Subcommand: "breaker", SubcommandArgs: []string{"clear", id, "--allow", "1"}}
	if code := runBreaker(inv); code != exitUsage {
		t.Fatalf("nonterminal clear returned %d", code)
	}
	if clears, err := store.Clearances(id); err != nil || len(clears) != 0 {
		t.Fatalf("agent cleared channel: %+v %v", clears, err)
	}
	// The same existing person-authorized clearing path accepts channel IDs and limits.
	limit := 4.0
	if err := clearTrip(store, breaker.Clearance{Session: id, Limit: &limit}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	clears, err := store.Clearances(id)
	if err != nil || len(clears) != 1 || clears[0].By == "" || clears[0].Cap != trip.Cap {
		t.Fatalf("clearances %+v: %v", clears, err)
	}
}
