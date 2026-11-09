package benchharness

import (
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
