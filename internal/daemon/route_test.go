package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/eval"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/proxy/routing"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// The daemon reads the routes file at each spawn: none is no route, one it can't read
// is a refusal the parent's log will carry, and a good one routes a fresh child.
func TestNativeRoutesByTheFile(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC)
	n := &Native{Routes: routing.Path(dir), Now: func() time.Time { return now }}
	if _, ok, refused := n.route(routing.SegmentChild, "big"); ok || len(refused) != 0 {
		t.Fatalf("no file: %v %v", ok, refused)
	}

	if err := os.MkdirAll(filepath.Dir(n.Routes), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(n.Routes, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, refused := n.route(routing.SegmentChild, "big"); ok || len(refused) != 1 {
		t.Fatalf("bad file: %v %v", ok, refused)
	}

	cost := func(v float64) *float64 { return &v }
	r := &eval.Report{SchemaVersion: 1, RunsPerArm: 5, PriceVersion: ledger.DefaultPrices().Version,
		Source: eval.Source{Session: "ses_c", Model: "big"},
		Arms: []eval.ArmReport{
			{Name: "baseline", Baseline: true, Observed: 5, Success: eval.Rate{K: 5, N: 5}, CostUSD: cost(1), CostRuns: 5, CostComplete: true},
			{Name: "s", Variant: eval.Variant{Model: "small"}, Observed: 5, Success: eval.Rate{K: 5, N: 5}, CostUSD: cost(0.1), CostRuns: 5, CostComplete: true},
		},
		Comparisons: []eval.Comparison{{Arm: "s", Pairs: 5, CostPairs: 5,
			Success: eval.SuccessDelta{Baseline: eval.Rate{K: 5, N: 5}, Arm: eval.Rate{K: 5, N: 5}},
			CostUSD: eval.Interval{Mean: -0.9, Lo: -1, Hi: -0.8, Defined: true}}}}
	raw, _ := json.Marshal(r)
	rc, err := routing.FromReport(r, "s", raw, now)
	if err != nil {
		t.Fatal(err)
	}
	table := &routing.Table{}
	if err := table.Add(routing.Proposal{Segment: routing.SegmentChild, From: "big", To: "small", Receipt: &rc}, routing.DefaultPolicy(r.PriceVersion), now); err != nil {
		t.Fatal(err)
	}
	if err := table.Save(n.Routes); err != nil {
		t.Fatal(err)
	}
	d, ok, refused := n.route(routing.SegmentChild, "big")
	if !ok || d.To != "small" || len(refused) != 0 {
		t.Fatalf("route: %+v %v %v", d, ok, refused)
	}
	if _, ok, _ := n.route(routing.SegmentWake, "big"); ok {
		t.Fatal("a wake was routed")
	}
}

// A session with no model of its own runs on the daemon's default only until that
// model has answered it; a new default after that is for new sessions.
func TestADefaultModelSessionIsPinnedToo(t *testing.T) {
	store := sessionlog.NewStore(t.TempDir())
	ctx := context.Background()
	log, lease, err := store.Create(ctx, event.SessionMeta{ID: "ses_d", Kind: "native", CreatedAtMs: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	defer lease.Release()
	n := &Native{}
	s := api.NativeSession{Meta: event.SessionMeta{ID: "ses_d"}, Log: log, Lease: lease}
	if got, err := n.followProject(s); err != nil || got.Meta.Model != "" {
		t.Fatalf("before an answer: %q %v", got.Meta.Model, err)
	}
	for i, body := range []event.Body{
		event.ContextPrefix{Family: "anthropic", Model: "first"},
		event.ModelOutput{Family: "anthropic", Items: []json.RawMessage{json.RawMessage(`{"type":"text","text":"hi"}`)}},
	} {
		if _, err := log.Append(ctx, lease.Epoch(), event.Item{ID: event.ItemID(fmt.Sprint("i", i)), Version: event.Version, Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := n.followProject(s); err != nil || got.Meta.Model != "first" {
		t.Fatalf("after an answer: %q %v", got.Meta.Model, err)
	}
}
