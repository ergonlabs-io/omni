package benchharness

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/ledger"
)

func i64(n int64) *int64 { return &n }

// dryRun is a recorded run with made-up usage. Nothing here calls a model.
func dryRun(task, harness string, rep, calls int, uncached, read, output int64) *RunResult {
	return &RunResult{Task: task, Harness: harness, Replicate: rep, Attempt: 1, Status: StatusPassed,
		Usage: Usage{Calls: calls, Tokens: ledger.Tokens{Uncached: i64(uncached), CacheRead: i64(read), CacheWrite: i64(0), Output: i64(output)}}}
}

func TestEstimateProjectsFromDryRunUsageAtListPrice(t *testing.T) {
	// Sonnet 5.5 is priced per million tokens; one task of 1M uncached input and
	// 100k output over 10 calls costs input*rate_in + output*rate_out.
	prices := ledger.DefaultPrices()
	at := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	one := ledger.Row{Model: "claude-sonnet-5-5", Time: at, Tokens: ledger.Tokens{Uncached: i64(100_000), CacheRead: i64(0), CacheWrite: i64(0), Output: i64(10_000)}}
	perCall := *prices.Cost(one).Effective
	if perCall <= 0 {
		t.Fatalf("no price for the test model: %+v", prices.Cost(one))
	}

	var dry []*RunResult
	for _, task := range []string{"t1", "t2", "t3", "t4", "t5"} {
		for rep := 1; rep <= 2; rep++ {
			dry = append(dry, dryRun(task, "omni-native", rep, 10, 1_000_000, 0, 100_000))
		}
	}
	e, err := BuildEstimate(EstimateInput{Dry: dry, Model: "claude-sonnet-5-5", Tasks: 30, N: 5,
		Harnesses: []string{"omni-native"}, At: at})
	if err != nil {
		t.Fatal(err)
	}
	h := e.Harnesses[0]
	if want := perCall * 10; math.Abs(h.PerRun.Expected-want) > 1e-9 {
		t.Errorf("per run %g, want %g (10 calls at %g)", h.PerRun.Expected, want, perCall)
	}
	if want := perCall * 10 * 150; math.Abs(e.Total.Expected-want) > 1e-6 || h.Runs != 150 {
		t.Errorf("campaign %g over %d runs, want %g over 150", e.Total.Expected, h.Runs, want)
	}
	// Every task cost the same, so there is no spread, and the range is a point.
	if e.Total.Low != e.Total.Expected || e.Total.High != e.Total.Expected {
		t.Errorf("range %+v for tasks that all cost the same", e.Total)
	}
	if h.DryTasks != 5 || h.DryRuns != 10 || h.CallsRun != 10 {
		t.Errorf("%+v", h)
	}
}

func TestEstimateRangeWidensWithTaskSpreadAndCeilingIsTheDearestTask(t *testing.T) {
	at := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	var dry []*RunResult
	for i, size := range []int64{1, 2, 3, 4, 10} {
		dry = append(dry, dryRun("t"+string(rune('1'+i)), "omni-native", 1, 5, size*500_000, 0, size*50_000))
	}
	e, err := BuildEstimate(EstimateInput{Dry: dry, Model: "claude-sonnet-5-5", Tasks: 20, N: 5, Harnesses: []string{"omni-native"}, At: at})
	if err != nil {
		t.Fatal(err)
	}
	r := e.Total
	if !(r.Low < r.Expected && r.Expected < r.High && r.High < r.Ceiling) {
		t.Errorf("want low < expected < high < ceiling, got %+v", r)
	}
	if r.Low < 0 {
		t.Errorf("a negative cost %g", r.Low)
	}
	// The ceiling is the dearest task (10 units) for all 100 runs; expected is the mean (4 units).
	if ratio := r.Ceiling / r.Expected; math.Abs(ratio-10.0/4.0) > 1e-9 {
		t.Errorf("ceiling is %.3f times expected, want 2.5", ratio)
	}
	text := e.Text()
	for _, w := range []string{"Cost projection for 20 tasks x 5 replicates", "ceiling", "95% t interval", "No call was made"} {
		if !strings.Contains(text, w) {
			t.Errorf("text lacks %q:\n%s", w, text)
		}
	}
}

func TestEstimateRefusesWhatItCannotPrice(t *testing.T) {
	at := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	dry := []*RunResult{dryRun("t1", "omni-native", 1, 3, 100, 0, 10)}
	if _, err := BuildEstimate(EstimateInput{Dry: dry, Model: "no-such-model", Tasks: 5, N: 5, Harnesses: []string{"omni-native"}, At: at}); err == nil ||
		!strings.Contains(err.Error(), "no price") {
		t.Errorf("unpriced model: %v", err)
	}
	if _, err := BuildEstimate(EstimateInput{Dry: dry, Model: "claude-sonnet-5-5", Tasks: 5, N: 5, Harnesses: []string{"omni-native", "opencode"}, At: at}); err == nil ||
		!strings.Contains(err.Error(), "opencode") {
		t.Errorf("a harness with no dry run was projected anyway: %v", err)
	}
	// Runs with no usage are not zero-cost runs.
	empty := []*RunResult{{Task: "t1", Harness: "omni-native", Replicate: 1, Status: StatusPassed}}
	if _, err := BuildEstimate(EstimateInput{Dry: empty, Model: "claude-sonnet-5-5", Tasks: 5, N: 5, Harnesses: []string{"omni-native"}, At: at}); err == nil {
		t.Error("a dry run with no recorded usage gave an estimate")
	}
}

func TestEstimateWarnsOnAShortDryRun(t *testing.T) {
	at := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	dry := []*RunResult{dryRun("t1", "omni-native", 1, 3, 100_000, 0, 10_000)}
	e, err := BuildEstimate(EstimateInput{Dry: dry, Model: "claude-sonnet-5-5", Tasks: 30, N: 5, Harnesses: []string{"omni-native"}, At: at})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(e.Notes, "\n")
	for _, w := range []string{"fewer than the 5", "Fewer than 2 tasks", "not certainty"} {
		if !strings.Contains(joined, w) {
			t.Errorf("notes lack %q:\n%s", w, joined)
		}
	}
}
