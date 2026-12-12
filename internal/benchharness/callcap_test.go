package benchharness

import (
	"encoding/json"
	"os"
	"path/filepath"

	"context"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTheBudgetStopsAtTheCapAndSpendsNothingPastIt(t *testing.T) {
	b := NewCallBudget(3, 1)
	if !b.Take() || !b.Take() || b.Exhausted() == false {
		t.Fatalf("2 calls were left of 3 with 1 used: used %d", b.Used())
	}
	if b.Take() || b.Used() != 3 {
		t.Errorf("a call past the cap was taken: used %d", b.Used())
	}
	if none := NewCallBudget(0, 99); !none.Take() || none.Exhausted() {
		t.Error("no cap should never run out")
	}
}

func TestTheGateRefusesPastTheCampaignCapAndTellsTheRun(t *testing.T) {
	var reached atomic.Int64
	g, url := gateFor(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { reached.Add(1) }))
	g.Budget = NewCallBudget(2, 0)
	capped := g.Capped()
	for i := 1; i <= 3; i++ {
		resp := post(t, url+"/v1/messages", `{"model":"m"}`)
		if want := map[bool]int{true: http.StatusForbidden, false: http.StatusOK}[i > 2]; resp.StatusCode != want {
			t.Errorf("call %d: status %d, want %d", i, resp.StatusCode, want)
		}
	}
	if reached.Load() != 2 {
		t.Errorf("%d calls reached the model, want 2", reached.Load())
	}
	select {
	case <-capped:
	default:
		t.Error("the run wasn't told")
	}
	if !g.Stats().CallCapped {
		t.Error("stats don't say the cap stopped the run")
	}
	// A token count is not a generation call.
	g.Budget = NewCallBudget(1, 1)
	if resp := post(t, url+"/v1/messages/count_tokens", `{"model":"m"}`); resp.StatusCode != http.StatusOK {
		t.Errorf("count_tokens: %d", resp.StatusCode)
	}
}

func TestACapMidRunIsLimitedNotFailed(t *testing.T) {
	task, base := fixture(t)
	engine := newFakeEngine(t, base)
	model := serve(t, &Scripted{Model: "scripted-model", Steps: []Step{{Bash: `echo fixed > code.txt`}, {Text: "Done."}}})
	r := runFixture(t, RunConfig{Engine: engine, Task: task, Harness: &miniAgent{engine: engine}, ModelURL: model, Budget: NewCallBudget(1, 0)})
	if r.Status != StatusCallCap {
		t.Fatalf("status %s, want %s: %s", r.Status, StatusCallCap, r.Error)
	}
	if r.Usage.Calls != 1 {
		t.Errorf("the wire saw %d calls, want the 1 the cap allowed", r.Usage.Calls)
	}
	if scored(r) {
		t.Error("a capped run would be scored")
	}
	if engine.live["c1"] || engine.live["c2"] {
		t.Error("a container outlived its capped run")
	}
}

func TestACampaignStopsAtItsCapAndResumesFromTheJournalsCalls(t *testing.T) {
	task, base := fixture(t)
	fake := newFakeEngine(t, base)
	out := t.TempDir()
	c := campaign(t, fake, fake, task, out, &miniAgent{engine: fake}) // a run is 2 calls
	c.N = 4
	c.MaxCallsTotal = 5
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if err := c.Run(ctx); err != nil {
		t.Fatal(err)
	}
	runs, _ := ReadJournal(out)
	var passed, capped, calls int
	for _, r := range runs {
		calls += r.Usage.Calls
		switch r.Status {
		case StatusPassed:
			passed++
		case StatusCallCap:
			capped++
		}
	}
	if len(runs) != 3 || passed != 2 || capped != 1 || calls != 5 || !c.CapReached {
		t.Fatalf("journal of %d: %d passed, %d capped, %d calls, cap reached %v: %+v", len(runs), passed, capped, calls, c.CapReached, runs)
	}

	made := fake.next
	if err := c.Run(ctx); err != nil || fake.next != made {
		t.Errorf("resumed with the cap still used up: %v, %d new containers", err, fake.next-made)
	}

	// Room for 3 more calls: the journal's 5 count, so the capped run (1 call) redoes and
	// finishes with 2, leaving 1 call that can't finish another run.
	c.MaxCallsTotal = 8
	if err := c.Run(ctx); err != nil {
		t.Fatal(err)
	}
	runs, _ = ReadJournal(out)
	total := 0
	for _, r := range runs {
		total += r.Usage.Calls
	}
	if total > 8 {
		t.Errorf("%d calls made against a cap of 8", total)
	}
	if got := Latest(runs); got[2].Status != StatusPassed {
		t.Errorf("the capped run wasn't redone: %+v", got[2])
	}
}

func TestACapIsNotAFailureInTheReport(t *testing.T) {
	runs := []*RunResult{
		{Task: "t", Harness: "mini", Replicate: 1, Status: StatusPassed, Reward: 1, Usage: Usage{Calls: 2}},
		{Task: "t", Harness: "mini", Replicate: 2, Status: StatusCallCap, Usage: Usage{Calls: 1}},
	}
	rep := BuildReport(ReportContext{Set: SetFixture, Model: "m", N: 2, MaxCallsTotal: 3}, runs)
	if rep.Harnesses[0].Scored != 1 || rep.Harnesses[0].Passed != 1 {
		t.Errorf("a capped run counted: %+v", rep.Harnesses[0])
	}
	if rep.Context.CallsMade != 3 {
		t.Errorf("calls made %d, want 3", rep.Context.CallsMade)
	}
	if md := rep.Markdown(); !strings.Contains(md, "limited to 3 model calls") || !strings.Contains(md, StatusCallCap) {
		t.Errorf("the report doesn't say the cap stopped it:\n%s", md)
	}
}

func TestAResumeCountsCallsOfARunThatWasCutShort(t *testing.T) {
	out := t.TempDir()
	dir := filepath.Join(out, "runs", "demo", "mini", "1-1")
	wire := filepath.Join(dir, "wire", "s1")
	if err := os.MkdirAll(wire, 0o755); err != nil {
		t.Fatal(err)
	}
	rows := strings.Repeat("{}\n", 4)
	if err := os.WriteFile(filepath.Join(wire, ledger.RowsFile), []byte(rows), 0o644); err != nil {
		t.Fatal(err)
	}
	c := &Campaign{Out: out}
	if got := c.callsMade(nil); got != 4 {
		t.Errorf("a run never journaled: %d calls counted, want its 4 wire rows", got)
	}
	journal := []*RunResult{{Dir: dir, Usage: Usage{Calls: 4}}, {Dir: filepath.Join(out, "runs", "demo", "mini", "2-1"), Usage: Usage{Calls: 3}}}
	if got := c.callsMade(journal); got != 7 {
		t.Errorf("a journaled run was counted twice or missed: %d, want 7", got)
	}
}

func TestTheSpendCapCountsCallsNotYetOnTheMeterAtTheDearest(t *testing.T) {
	spent := 0.40
	b := NewCallBudget(0, 0)
	b.HoldSpend(1.00, 0.25, func() float64 { return spent })
	b.settle = time.Hour // nothing leaves the meter's blind spot in this test
	// $0.40 spent: room for two calls at $0.25 that aren't on the meter yet, not three.
	if !b.Take() || !b.Take() {
		t.Fatal("two calls fit under the cap")
	}
	if b.Take() {
		t.Error("a third call could take spend to $1.15, past the $1.00 cap")
	}
	if !b.Exhausted() || !b.SpendHit() || !strings.Contains(b.Why(), "$1.00 of model spend") {
		t.Errorf("exhausted %v, spend hit %v, why %q", b.Exhausted(), b.SpendHit(), b.Why())
	}

	// A call that has ended stays counted until the recorder has had time to write it.
	b = NewCallBudget(0, 0)
	b.HoldSpend(1.00, 0.25, func() float64 { return spent })
	b.settle = 50 * time.Millisecond
	b.Take()
	b.Take()
	b.Done()
	spent = 0.45 // the first call's row landed, at $0.05
	deadline := time.Now().Add(5 * time.Second)
	for !func() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.open == 1 }() {
		if time.Now().After(deadline) {
			t.Fatal("an ended call never left the meter's blind spot")
		}
		// sleep: polls for the settle time to pass; the budget tells nobody when it does.
		time.Sleep(10 * time.Millisecond)
	}
	if !b.Take() {
		t.Error("$0.45 spent and one call open at $0.25: one more fits under $1.00")
	}
}

func TestTheSpendMeterPricesEveryRunsWireAndSkipsRefusals(t *testing.T) {
	out := t.TempDir()
	in, outTok := int64(1_000_000), int64(0)
	write := func(dir string, rows ...ledger.Row) {
		p := filepath.Join(out, "runs", "t", "h", dir, "wire", "s", ledger.RowsFile)
		must(t, os.MkdirAll(filepath.Dir(p), 0o755))
		var b strings.Builder
		for _, r := range rows {
			line, err := json.Marshal(r)
			must(t, err)
			b.Write(line)
			b.WriteByte('\n')
		}
		must(t, os.WriteFile(p, []byte(b.String()), 0o644))
	}
	priced := ledger.Row{Model: "claude-sonnet-5-5", Time: priceDay, Status: 200, Tokens: ledger.Tokens{Uncached: &in, Output: &outTok}}
	one := ledger.DefaultPrices().Cost(priced)
	if one.Effective == nil {
		t.Fatal("the test model has no price")
	}
	write("1-1", priced, ledger.Row{Model: "claude-sonnet-5-5", Time: priceDay, Status: 429})
	write("1-2", priced, ledger.Row{Model: "unpriced", Time: priceDay, Status: 200, Tokens: ledger.Tokens{Uncached: &in, Output: &outTok}})
	m := &SpendMeter{Out: out, Prices: ledger.DefaultPrices(), PerCall: 7}
	if got, want := m.Spent(), 2**one.Effective+7; abs(got-want) > 1e-9 {
		t.Errorf("spent %g, want two priced calls, nothing for the 429 and the dearest for the unpriced one: %g", got, want)
	}
	write("2-1", priced)
	if got, want := m.Spent(), 3**one.Effective+7; abs(got-want) > 1e-9 {
		t.Errorf("after another run's call: spent %g, want %g", got, want)
	}
}

func abs(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}

func TestACampaignStopsAtItsSpendCap(t *testing.T) {
	task, base := fixture(t)
	fake := newFakeEngine(t, base)
	out := t.TempDir()
	c := campaign(t, fake, fake, task, out, &miniAgent{engine: fake}) // a run is 2 calls
	c.N = 4
	// The scripted model has no price, so each of its calls is metered at the dearest:
	// $1. Under $3.50 the first run's two calls fit, and four runs' eight can't.
	c.SpendCapUSD, c.Prices, c.PerCallUSD = 3.5, ledger.DefaultPrices(), 1
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if err := c.Run(ctx); err != nil {
		t.Fatal(err)
	}
	runs, _ := ReadJournal(out)
	var passed, capped, calls int
	for _, r := range runs {
		calls += r.Usage.Calls
		switch r.Status {
		case StatusPassed:
			passed++
		case StatusCallCap:
			capped++
		}
	}
	if passed < 1 || capped < 1 || calls > 3 || !c.CapReached || !c.Budget.SpendHit() {
		t.Fatalf("journal of %d: %d passed, %d capped, %d calls ($%d at $1 each, cap $3.50), cap reached %v", len(runs), passed, capped, calls, calls, c.CapReached)
	}
	rep := BuildReport(ReportContext{Set: SetFixture, Model: "m", N: 4, SpendCapUSD: 3.5}, runs)
	if md := rep.Markdown(); !strings.Contains(md, "spend was held to $3.50") {
		t.Errorf("the report doesn't say the spend cap stopped the campaign:\n%s", md)
	}
}
