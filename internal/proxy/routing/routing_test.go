package routing

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/eval"
)

var now = time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)

func usd(v float64) *float64 { return &v }

// report is what `omni eval fork --baseline --variant model=cheap` writes, for a run
// from turn 0 of a child session, where cheap did as well for less.
func report() *eval.Report {
	return &eval.Report{
		SchemaVersion: eval.SchemaVersion,
		Source:        eval.Source{Session: "ses_child", Turn: 0, Seq: 4, Prompt: "fix the test", Model: "big"},
		RunsPerArm:    5,
		Checks:        []string{"tests"},
		PriceVersion:  "2026-10-30",
		Arms: []eval.ArmReport{
			{Name: eval.BaselineName, Baseline: true, Runs: 5, Observed: 5, Success: eval.Rate{K: 4, N: 5},
				CostUSD: usd(0.20), CostRuns: 5, CostComplete: true},
			{Name: "model=cheap", Variant: eval.Variant{Name: "model=cheap", Model: "cheap"}, Runs: 5, Observed: 5,
				Success: eval.Rate{K: 4, N: 5}, CostUSD: usd(0.05), CostRuns: 5, CostComplete: true},
		},
		Comparisons: []eval.Comparison{{
			Arm: "model=cheap", Pairs: 5,
			Success:   eval.SuccessDelta{Baseline: eval.Rate{K: 4, N: 5}, Arm: eval.Rate{K: 4, N: 5}, BetterOnly: 1, WorseOnly: 1, P: 1},
			CostPairs: 5,
			CostUSD:   eval.Interval{N: 5, Mean: -0.15, Lo: -0.18, Hi: -0.12, Defined: true, SD: 0.02},
		}},
	}
}

func receipt(t *testing.T, edit func(*eval.Report)) *Receipt {
	t.Helper()
	r := report()
	if edit != nil {
		edit(r)
	}
	raw, _ := json.Marshal(r)
	rc, err := FromReport(r, "model=cheap", raw, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return &rc
}

func proposal(rc *Receipt) Proposal {
	return Proposal{Segment: SegmentChild, From: "big", To: "cheap", Receipt: rc}
}

func reason(err error) string {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Reason
	}
	return ""
}

func TestAGoodReceiptRoutes(t *testing.T) {
	rc := receipt(t, nil)
	if rc.Baseline != "big" || rc.Candidate != "cheap" || rc.Pairs != 5 || rc.Replayed.Session != "ses_child" ||
		rc.BaselineSuccess.String() != "4/5" || !rc.CostComplete || rc.CostDelta.Hi != -0.12 || len(rc.ReportSHA256) != 64 {
		t.Fatalf("receipt: %+v", rc)
	}
	if err := proposal(rc).Check(DefaultPolicy("2026-10-30"), now); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rc.Summary(), "cheap vs big") {
		t.Errorf("summary: %s", rc.Summary())
	}
}

func TestProposalsAreRefused(t *testing.T) {
	pol := DefaultPolicy("2026-10-30")
	for name, tc := range map[string]struct {
		p    func() Proposal
		want string
	}{
		"no receipt": {func() Proposal { return proposal(nil) }, RefusedNoReceipt},
		"a wake": {func() Proposal {
			p := proposal(receipt(t, nil))
			p.Segment = SegmentWake
			return p
		}, RefusedNotFresh},
		"compaction": {func() Proposal {
			p := proposal(receipt(t, nil))
			p.Segment = SegmentCompaction
			return p
		}, RefusedNotFresh},
		"a fork": {func() Proposal {
			p := proposal(receipt(t, nil))
			p.Segment = SegmentFork
			return p
		}, RefusedNotFresh},
		"the main thread": {func() Proposal {
			p := proposal(receipt(t, nil))
			p.Segment = SegmentMain
			return p
		}, RefusedNotFresh},
		"edited by hand": {func() Proposal {
			rc := receipt(t, nil)
			rc.WorseOnly = 0
			return proposal(rc)
		}, RefusedAltered},
		"other models": {func() Proposal {
			p := proposal(receipt(t, nil))
			p.To = "cheaper"
			return p
		}, RefusedMismatch},
		"replayed context": {func() Proposal {
			return proposal(receipt(t, func(r *eval.Report) { r.Source.Turn = 3 }))
		}, RefusedStaleSource},
		"no baseline": {func() Proposal {
			return proposal(receipt(t, func(r *eval.Report) { r.Comparisons = nil }))
		}, RefusedFailing},
		"too few pairs": {func() Proposal {
			return proposal(receipt(t, func(r *eval.Report) { r.Comparisons[0].Pairs = 3 }))
		}, RefusedFailing},
		"worse": {func() Proposal {
			return proposal(receipt(t, func(r *eval.Report) {
				r.Comparisons[0].Success.WorseOnly, r.Comparisons[0].Success.Arm.K = 2, 3
			}))
		}, RefusedFailing},
		"baseline never passed": {func() Proposal {
			return proposal(receipt(t, func(r *eval.Report) { r.Comparisons[0].Success.Baseline.K = 0 }))
		}, RefusedFailing},
		"not cheaper": {func() Proposal {
			return proposal(receipt(t, func(r *eval.Report) { r.Comparisons[0].CostUSD.Hi = 0.01 }))
		}, RefusedFailing},
		"unpriced": {func() Proposal {
			return proposal(receipt(t, func(r *eval.Report) { r.Arms[1].CostRuns = 4 }))
		}, RefusedFailing},
		"a prompt variant": {func() Proposal {
			return proposal(receipt(t, func(r *eval.Report) { r.Arms[1].Variant.Prompt = "be quick" }))
		}, RefusedFailing},
		"old prices": {func() Proposal {
			return proposal(receipt(t, func(r *eval.Report) { r.PriceVersion = "2026-01-01" }))
		}, RefusedStale},
	} {
		t.Run(name, func(t *testing.T) {
			err := tc.p().Check(pol, now)
			if got := reason(err); got != tc.want {
				t.Fatalf("refused %q (%v), want %q", got, err, tc.want)
			}
		})
	}
	// Too old, measured at the moment of use.
	if got := reason(proposal(receipt(t, nil)).Check(pol, now.Add(31*24*time.Hour))); got != RefusedStale {
		t.Fatalf("an old receipt: %q", got)
	}
}

func TestFromReportRefusesWhatIsNoReceipt(t *testing.T) {
	r := report()
	for _, arm := range []string{eval.BaselineName, "model=other"} {
		if _, err := FromReport(r, arm, nil, now); err == nil {
			t.Errorf("%s made a receipt", arm)
		}
	}
}

// A route is checked when it is used, not only when added: a receipt that has since
// gone stale stops routing, and says why.
func TestTheTableChecksAtUse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "routing", "routes.json")
	pol := DefaultPolicy("2026-10-30")
	tbl, err := Load(path)
	if err != nil || len(tbl.Proposals) != 0 {
		t.Fatalf("empty load: %v %v", tbl, err)
	}
	if err := tbl.Add(proposal(nil), pol, now); reason(err) != RefusedNoReceipt {
		t.Fatalf("added without a receipt: %v", err)
	}
	rc := receipt(t, nil)
	if err := tbl.Add(proposal(rc), pol, now); err != nil {
		t.Fatal(err)
	}
	if err := tbl.Save(path); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("routes file: %v %v", fi, err)
	}
	tbl, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	d, ok, refused := tbl.Route(SegmentChild, "big", pol, now)
	if !ok || d.To != "cheap" || d.Receipt.ID != rc.ID || len(refused) != 0 {
		t.Fatalf("route: %+v %v %v", d, ok, refused)
	}
	for _, seg := range []Segment{SegmentWake, SegmentCompaction, SegmentFork, SegmentMain} {
		if _, ok, _ := tbl.Route(seg, "big", pol, now); ok {
			t.Fatalf("%s was routed", seg)
		}
	}
	if _, ok, refused := tbl.Route(SegmentChild, "big", pol, now.Add(40*24*time.Hour)); ok || len(refused) != 1 || reason(refused[0]) != RefusedStale {
		t.Fatalf("stale route: %v %v", ok, refused)
	}
	if _, ok, _ := tbl.Route(SegmentChild, "big", DefaultPolicy("2027-01-01"), now); ok {
		t.Fatal("routed on a receipt priced with another table")
	}
	if _, err := tbl.Remove(rc.ID[:8]); err != nil || len(tbl.Proposals) != 0 {
		t.Fatalf("remove: %v %d", err, len(tbl.Proposals))
	}
}
