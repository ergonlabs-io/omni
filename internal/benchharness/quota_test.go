package benchharness

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// dailyQuota is what OpenRouter's free tier answers once the day's requests are gone.
func dailyQuota(reset time.Time) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "1000")
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", fmt.Sprint(reset.UnixMilli()))
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"code":429,"message":"Rate limit exceeded: free-models-per-day-high-balance.","metadata":{"headers":{}}}}`)
	}
}

func TestADailyQuotaIsRefusedAtOnceAndTheRunIsTold(t *testing.T) {
	var reached atomic.Int64
	reset := time.Now().Add(7 * time.Hour)
	quota := dailyQuota(reset)
	g, url := gateFor(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached.Add(1); quota(w, r) }))
	g.MaxHold = time.Hour // a held call would blow this test's patience, not its limit
	ch := g.Quota()
	began := time.Now()
	resp := post(t, url+"/v1/messages", `{"model":"m"}`)
	if resp.StatusCode != http.StatusTooManyRequests || time.Since(began) > 5*time.Second {
		t.Fatalf("status %d after %s", resp.StatusCode, time.Since(began))
	}
	select {
	case <-ch:
	default:
		t.Fatal("the run wasn't told")
	}
	// The next call never leaves the gate.
	post(t, url+"/v1/messages", `{"model":"m"}`)
	if reached.Load() != 1 {
		t.Errorf("%d calls reached the model, want 1", reached.Load())
	}
	s := g.Stats()
	if !s.QuotaHit || s.HoldBlown || s.Held != 0 || s.QuotaReset.UnixMilli() != reset.UnixMilli() {
		t.Errorf("stats: %+v", s)
	}
	if len(s.Refused) == 0 || !strings.HasPrefix(s.Refused[0], QuotaReason) || !strings.Contains(s.Refused[0], "UTC") {
		t.Errorf("refusal not recorded with a reason and reset: %q", s.Refused)
	}
}

func TestRemainingZeroWithAFarResetIsAQuotaButAShortOneIsNot(t *testing.T) {
	now := time.Now()
	h := func(remaining string, reset time.Time) http.Header {
		return http.Header{"X-Ratelimit-Remaining": {remaining}, "X-Ratelimit-Reset": {fmt.Sprint(reset.UnixMilli())}}
	}
	if _, ok := quotaExhausted(h("0", now.Add(3*time.Hour)), []byte(`{}`), now); !ok {
		t.Error("remaining 0 with a reset hours off is a daily quota")
	}
	if _, ok := quotaExhausted(h("0", now.Add(20*time.Second)), []byte(`{}`), now); ok {
		t.Error("a limit that resets in seconds is waited out")
	}
	if _, ok := quotaExhausted(h("5", now.Add(3*time.Hour)), []byte(`{}`), now); ok {
		t.Error("calls remain, so it isn't a quota")
	}
	if _, ok := quotaExhausted(http.Header{}, []byte(`free-models-per-day`), now); !ok {
		t.Error("the code alone is a quota, even with no headers")
	}
}

func TestAnOrdinary429IsStillWaitedOutAndRetried(t *testing.T) {
	var n atomic.Int64
	g, url := gateFor(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", fmt.Sprint(time.Now().Add(5*time.Second).UnixMilli()))
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"error":{"message":"Rate limit exceeded: free-models-per-min."}}`)
		}
	}))
	if resp := post(t, url+"/v1/messages", `{"model":"m"}`); resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if n.Load() != 2 || g.Stats().QuotaHit || g.Stats().RateLimit != 1 {
		t.Errorf("calls %d, stats %+v", n.Load(), g.Stats())
	}
}

func TestAQuotaMidRunIsQuotaExhaustedNotFailed(t *testing.T) {
	task, base := fixture(t)
	engine := newFakeEngine(t, base)
	reset := time.Now().Add(5 * time.Hour)
	model := serve(t, dailyQuota(reset))
	began := time.Now()
	r := runFixture(t, RunConfig{Engine: engine, Task: task, Harness: &miniAgent{engine: engine}, ModelURL: model, MaxHold: time.Hour})
	if r.Status != StatusQuota || scored(r) || r.QuotaReset == "" {
		t.Fatalf("status %s reset %q: %s", r.Status, r.QuotaReset, r.Error)
	}
	if time.Since(began) > 30*time.Second {
		t.Errorf("the run took %s", time.Since(began))
	}
	if len(r.Refused) == 0 || !strings.HasPrefix(r.Refused[0], QuotaReason) {
		t.Errorf("runs.jsonl would not say why: %q", r.Refused)
	}
	if engine.live["c1"] || engine.live["c2"] {
		t.Error("a container outlived its run")
	}
}

func TestACampaignStopsAtADailyQuotaAndWontStartAgainBeforeTheReset(t *testing.T) {
	task, base := fixture(t)
	fake := newFakeEngine(t, base)
	out := t.TempDir()
	var hits atomic.Int64
	reset := time.Now().Add(5 * time.Hour)
	quota := dailyQuota(reset)
	c := campaign(t, fake, fake, task, out, &miniAgent{engine: fake})
	c.N = 3
	c.MaxHold = time.Hour
	c.Backend = func(*Task) (string, func(), error) {
		return serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); quota(w, r) })), func() {}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := c.Run(ctx); err != nil {
		t.Fatal(err)
	}
	runs, _ := ReadJournal(out)
	if len(runs) != 1 || runs[0].Status != StatusQuota || !c.QuotaStopped || c.QuotaReset.UnixMilli()/1000 != reset.UnixMilli()/1000 {
		t.Fatalf("journal of %d, stopped %v reset %v: %+v", len(runs), c.QuotaStopped, c.QuotaReset, runs)
	}
	if !strings.Contains(QuotaMessage(c.QuotaReset), "UTC") {
		t.Error("the message gives no UTC time")
	}
	// A resume before the reset starts nothing and makes no call.
	made, calls := fake.next, hits.Load()
	if err := c.Run(ctx); err != nil || fake.next != made || hits.Load() != calls || !c.QuotaStopped {
		t.Errorf("resume: %v, %d new containers, %d new calls", err, fake.next-made, hits.Load()-calls)
	}
	// After the reset it tries again.
	runs[0].QuotaReset = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	if c.stopForQuota(runs) {
		t.Error("still stopped after the reset")
	}
}

// A run reads the gate's stats the moment Quota closes, so the reason has to be there by then.
func TestTheQuotaReasonIsRecordedBeforeTheRunIsTold(t *testing.T) {
	for i := 0; i < 20; i++ {
		g, url := gateFor(t, dailyQuota(time.Now().Add(6*time.Hour)))
		ch := g.Quota()
		got := make(chan GateStats, 1)
		go func() { <-ch; got <- g.Stats() }()
		post(t, url+"/v1/messages", `{"model":"m"}`)
		s := <-got
		if len(s.Refused) != 1 || !strings.HasPrefix(s.Refused[0], QuotaReason) {
			t.Fatalf("round %d: stats at the close say %q", i, s.Refused)
		}
	}
}
