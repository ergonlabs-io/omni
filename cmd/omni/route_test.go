package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/eval"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/proxy/routing"
)

func routeReport(t *testing.T, dir string, worse bool) string {
	t.Helper()
	cost := func(v float64) *float64 { return &v }
	r := eval.Report{
		SchemaVersion: eval.SchemaVersion, RunsPerArm: 5, Checks: []string{"tests"}, PriceVersion: ledger.DefaultPrices().Version,
		Source: eval.Source{Session: "ses_c", Turn: 0, Seq: 3, Prompt: "p", Model: "big"},
		Arms: []eval.ArmReport{
			{Name: "baseline", Baseline: true, Runs: 5, Observed: 5, Success: eval.Rate{K: 5, N: 5}, CostUSD: cost(0.2), CostRuns: 5, CostComplete: true},
			{Name: "model=small", Variant: eval.Variant{Name: "model=small", Model: "small"}, Runs: 5, Observed: 5, Success: eval.Rate{K: 5, N: 5}, CostUSD: cost(0.05), CostRuns: 5, CostComplete: true},
		},
		Comparisons: []eval.Comparison{{Arm: "model=small", Pairs: 5, CostPairs: 5,
			Success: eval.SuccessDelta{Baseline: eval.Rate{K: 5, N: 5}, Arm: eval.Rate{K: 5, N: 5}},
			CostUSD: eval.Interval{N: 5, Mean: -0.15, Lo: -0.16, Hi: -0.14, Defined: true}}},
	}
	if worse {
		r.Comparisons[0].Success.WorseOnly, r.Comparisons[0].Success.Arm.K = 2, 3
	}
	b, _ := json.Marshal(r)
	path := filepath.Join(dir, "report.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRouteAddListRemove(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	routes := routing.Path(dir)
	now := time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC)
	prices := ledger.DefaultPrices()
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := routeCommand(&out, routes, args, now, prices)
		return out.String(), err
	}

	// A report where the small model did worse is no receipt to route on.
	_, err := run("add", routeReport(t, dir, true), "--arm", "model=small")
	var f *failure
	if !errors.As(err, &f) || f.code != exitConfig || !strings.Contains(f.msg, "failing") {
		t.Fatalf("a failing receipt was added: %v", err)
	}
	if _, err := os.Stat(routes); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a refused route was written")
	}

	out, err := run("add", routeReport(t, dir, false), "--arm", "model=small")
	if err != nil || !strings.Contains(out, "on big now run on small") {
		t.Fatalf("add: %q %v", out, err)
	}
	out, err = run("list", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Routes []struct {
			From, To string
			Usable   bool
			Receipt  routing.Receipt
		}
	}
	if err := json.Unmarshal([]byte(out), &listed); err != nil || len(listed.Routes) != 1 || !listed.Routes[0].Usable || listed.Routes[0].Receipt.Replayed.Session != "ses_c" {
		t.Fatalf("list: %s %v", out, err)
	}
	// Forty days on, it is listed as not used, and why.
	var later bytes.Buffer
	if err := routeCommand(&later, routes, []string{"list"}, now.Add(40*24*time.Hour), prices); err != nil || !strings.Contains(later.String(), "not used") {
		t.Fatalf("stale list: %q %v", later.String(), err)
	}
	if out, err := run("remove", listed.Routes[0].Receipt.ID[:10]); err != nil || !strings.Contains(out, "Removed") {
		t.Fatalf("remove: %q %v", out, err)
	}
	if out, _ := run("list"); !strings.Contains(out, "No routes") {
		t.Fatalf("after remove: %q", out)
	}
}
