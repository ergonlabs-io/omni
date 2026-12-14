package breaker

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
)

const priced = "claude-fable-5" // $10 in, $50 out, per 1M

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock(at time.Time) *clock { return &clock{now: at} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

var start = time.Date(2026, 11, 5, 15, 0, 0, 0, time.Local)

func n(v int64) *int64 { return &v }

// answer is a response that used in tokens in and out tokens out.
func answer(model string, in, out int64) ledger.Response {
	return ledger.Response{Model: model, Tokens: ledger.Tokens{Uncached: n(in), Output: n(out)}}
}

type harness struct {
	t       *testing.T
	clock   *clock
	b       *Breaker
	trips   []Trip
	clears  []Clearance
	day     *Day
	store   *Store
	mu      sync.Mutex
	session string
}

func newHarness(t *testing.T, l Limits, opts ...func(*Config)) *harness {
	t.Helper()
	dir := t.TempDir()
	h := &harness{t: t, clock: newClock(start), day: OpenDay(filepath.Join(dir, "spend")), store: OpenStore(filepath.Join(dir, "breakers")), session: "ses-a"}
	cfg := Config{Session: h.session, Kind: KindWrapped, Limits: l, Day: h.day, Store: h.store, Now: h.clock.Now,
		OnTrip:  func(t Trip) { h.mu.Lock(); h.trips = append(h.trips, t); h.mu.Unlock() },
		OnClear: func(c Clearance, _ Trip) { h.mu.Lock(); h.clears = append(h.clears, c); h.mu.Unlock() },
	}
	for _, o := range opts {
		o(&cfg)
	}
	h.b = New(cfg)
	return h
}

// call sends a request with a body of its own and answers it.
func (h *harness) call(body string, status int, resp ledger.Response) *Trip {
	h.t.Helper()
	ticket, trip := h.b.Admit(Request{Model: priced, Body: []byte(body)})
	if trip != nil {
		return trip
	}
	ticket.Done(status, resp, ledger.ProviderAnthropic)
	return nil
}

func body(i int) string {
	return `{"model":"` + priced + `","messages":[{"role":"user","content":"step ` + string(rune('a'+i%26)) + strings.Repeat("x", i) + `"}]}`
}

func TestEachCapTrips(t *testing.T) {
	cases := []struct {
		cap    string
		limits Limits
		unit   string
	}{
		{CapSessionTokens, Limits{SessionTokens: 3000}, UnitTokens},
		{CapSessionDollars, Limits{SessionDollars: 0.04}, UnitDollars},
		{CapDayTokens, Limits{DayTokens: 3000}, UnitTokens},
		{CapDayDollars, Limits{DayDollars: 0.04}, UnitDollars},
	}
	for _, c := range cases {
		t.Run(c.cap, func(t *testing.T) {
			h := newHarness(t, c.limits)
			// Each call is 1100 tokens and $0.015: the third passes, the fourth can't.
			for i := range 3 {
				if trip := h.call(body(i), 200, answer(priced, 1000, 100)); trip != nil {
					t.Fatalf("call %d tripped: %+v", i, trip)
				}
			}
			trip := h.call(body(3), 200, answer(priced, 1000, 100))
			if trip == nil || trip.Cap != c.cap || trip.Unit != c.unit || trip.Value == nil || trip.Limit == 0 {
				t.Fatalf("got %+v", trip)
			}
			if !strings.Contains(trip.Text, "budget."+c.cap) {
				t.Errorf("text doesn't name the key: %s", trip.Text)
			}
			// It sticks, is told once, and is in the store for the CLI.
			if again := h.call(body(9), 200, answer(priced, 1, 1)); again == nil || again.Cap != c.cap {
				t.Errorf("second call: %+v", again)
			}
			if len(h.trips) != 1 {
				t.Errorf("told %d times", len(h.trips))
			}
			if got, err := h.store.Tripped(h.session); err != nil || got == nil || got.Cap != c.cap {
				t.Errorf("store: %+v %v", got, err)
			}
		})
	}
}

func TestWallClockTripsWithoutACall(t *testing.T) {
	h := newHarness(t, Limits{SessionMinutes: 30})
	h.clock.add(29 * time.Minute)
	if trip, _ := h.b.Check(); trip != nil {
		t.Fatalf("early: %+v", trip)
	}
	h.clock.add(time.Minute)
	trip, at := h.b.Check()
	if trip == nil || trip.Cap != CapSessionMinutes || *trip.Value != 30 || !at.Equal(h.clock.Now()) {
		t.Fatalf("got %+v at %v", trip, at)
	}
	if got := h.call(body(1), 200, answer(priced, 1, 1)); got == nil || got.Cap != CapSessionMinutes {
		t.Errorf("a call after: %+v", got)
	}
}

func TestUnpricedModelRunsUnderADollarCapAndStillCountsTokens(t *testing.T) {
	h := newHarness(t, Limits{SessionDollars: 5, DayDollars: 5})
	for i := range 3 {
		ticket, trip := h.b.Admit(Request{Model: "local-llama", Body: []byte(body(i))})
		if trip != nil {
			t.Fatalf("call %d: %+v", i, trip)
		}
		ticket.Done(200, answer("local-llama", 500, 5), ledger.ProviderOpenAI)
	}

	// With a token cap, it runs and its tokens count.
	h = newHarness(t, Limits{SessionTokens: 1_000_000})
	ticket, trip := h.b.Admit(Request{Model: "local-llama", Body: []byte(body(1))})
	if trip != nil {
		t.Fatal(trip)
	}
	ticket.Done(200, answer("local-llama", 500, 5), ledger.ProviderOpenAI)
	if got := h.b.Spent(); got.Tokens != 505 || got.Unpriced != 1 {
		t.Errorf("spent %+v", got)
	}
}

func TestAnAnswerWithNoUsageCantBeKeptToAndAFailureCostsNothing(t *testing.T) {
	h := newHarness(t, Limits{SessionTokens: 1_000_000})
	if trip := h.call(body(1), 529, ledger.Response{}); trip != nil {
		t.Fatal(trip)
	}
	if got := h.b.Spent(); got != (ledger.Spend{}) {
		t.Fatalf("a failure spent %+v", got)
	}
	if trip := h.call(body(2), 200, ledger.Response{Flags: []string{ledger.FlagNoUsage}}); trip != nil {
		t.Fatal(trip)
	}
	trip := h.call(body(3), 200, answer(priced, 1, 1))
	if trip == nil || trip.Cap != CapSessionTokens || trip.Value != nil {
		t.Fatalf("got %+v", trip)
	}
}

func TestLoopTripsOnTheFifthAnsweredRepeat(t *testing.T) {
	h := newHarness(t, Limits{})
	same := `{"model":"m","metadata":{"user_id":"run-1"},"system":"x-anthropic-billing-header: cch=1a2b3;","messages":[{"role":"user","content":"again"}]}`
	for i := range LoopRepeats - 1 {
		// What changes every call is taken out before comparing.
		varied := strings.Replace(strings.Replace(same, "run-1", "run-"+string(rune('a'+i)), 1), "1a2b3", "ff"+string(rune('0'+i)), 1)
		if trip := h.call(varied, 200, answer(priced, 10, 1)); trip != nil {
			t.Fatalf("repeat %d tripped", i+1)
		}
	}
	trip := h.call(same, 200, answer(priced, 10, 1))
	if trip == nil || trip.Cap != CapLoop || *trip.Value != LoopRepeats {
		t.Fatalf("got %+v", trip)
	}
}

func TestRetriesAreNotALoop(t *testing.T) {
	h := newHarness(t, Limits{})
	same := body(1)
	for i := range 3 * LoopRepeats {
		if trip := h.call(same, 529, ledger.Response{}); trip != nil {
			t.Fatalf("retry %d tripped", i)
		}
	}
	// Answers spread past the window are no loop either.
	for i := range 2 * LoopRepeats {
		h.clock.add(LoopWindow / 3)
		if trip := h.call(same, 200, answer(priced, 1, 1)); trip != nil {
			t.Fatalf("answer %d tripped", i)
		}
	}
}

func TestDayStartsAgainAtLocalMidnight(t *testing.T) {
	loc := time.FixedZone("UTC+5:30", 5*3600+1800)
	h := newHarness(t, Limits{DayTokens: 2000})
	h.clock.now = time.Date(2026, 11, 5, 23, 58, 0, 0, loc)
	for i := range 2 {
		if trip := h.call(body(i), 200, answer(priced, 1000, 0)); trip != nil {
			t.Fatalf("call %d: %+v", i, trip)
		}
	}
	if trip := h.call(body(2), 200, answer(priced, 1, 0)); trip == nil || trip.Cap != CapDayTokens {
		t.Fatalf("before midnight: %+v", trip)
	}
	// Past midnight there, the trip has room again once a person says so; the day's
	// own count has started over.
	h.clock.add(3 * time.Minute)
	if got, _ := h.day.Today(h.clock.Now(), ""); got != (ledger.Spend{}) {
		t.Errorf("new day already has %+v", got)
	}
	if got, _ := h.day.Today(time.Date(2026, 11, 5, 12, 0, 0, 0, loc), ""); got.Tokens != 2000 {
		t.Errorf("the day before has %+v", got)
	}
	if DayOf(h.clock.Now()) != "2026-11-06" {
		t.Errorf("day is %s", DayOf(h.clock.Now()))
	}
}

func TestDayIsSharedAcrossBreakersAndKinds(t *testing.T) {
	dir := t.TempDir()
	day := OpenDay(dir)
	c := newClock(start)
	a := New(Config{Session: "a", Kind: KindWrapped, Limits: Limits{DayTokens: 2500}, Day: day, Now: c.Now})
	// Another process has the same file open as a ledger of its own.
	b := New(Config{Session: "b", Kind: KindWrapped, Limits: Limits{DayTokens: 2500}, Day: OpenDay(dir), Now: c.Now})
	if err := day.Add(Entry{At: c.Now(), Session: "ses_native", Kind: KindNative, Spend: ledger.Spend{Tokens: 1000}}); err != nil {
		t.Fatal(err)
	}
	ta, _ := a.Admit(Request{Model: priced, Body: []byte(body(1))})
	ta.Done(200, answer(priced, 1000, 0), ledger.ProviderAnthropic)
	tb, trip := b.Admit(Request{Model: priced, Body: []byte(body(2))})
	if trip != nil {
		t.Fatal(trip)
	}
	tb.Done(200, answer(priced, 500, 0), ledger.ProviderAnthropic)
	_, trip = a.Admit(Request{Model: priced, Body: []byte(body(3))})
	if trip == nil || *trip.Value != 2500 {
		t.Fatalf("got %+v", trip)
	}
	if w, _ := day.Today(c.Now(), KindWrapped); w.Tokens != 1500 {
		t.Errorf("wrapped %+v", w)
	}
}

func TestAPersonClearsATrip(t *testing.T) {
	h := newHarness(t, Limits{SessionTokens: 1000})
	h.call(body(1), 200, answer(priced, 1000, 0))
	if trip := h.call(body(2), 200, answer(priced, 1, 0)); trip == nil {
		t.Fatal("no trip")
	}
	clear := func(limit, allow *float64) {
		t.Helper()
		if err := h.store.Clear(Clearance{ID: "c" + time.Now().String(), Session: h.session, Cap: CapSessionTokens, Limit: limit, Allow: allow, At: h.clock.Now(), By: "pat"}); err != nil {
			t.Fatal(err)
		}
	}
	// Not enough: the trip stands, and nothing is said to have cleared it.
	tiny := 0.5
	clear(nil, &tiny)
	if trip := h.call(body(3), 200, answer(priced, 1, 0)); trip == nil {
		t.Fatal("cleared by an allowance that leaves no room")
	}
	if len(h.clears) != 0 {
		t.Fatalf("told of %d clears", len(h.clears))
	}
	allow := 500.0
	clear(nil, &allow)
	if trip := h.call(body(4), 200, answer(priced, 400, 0)); trip != nil {
		t.Fatalf("still tripped: %+v", trip)
	}
	if len(h.clears) != 1 || h.clears[0].By != "pat" || *h.clears[0].Allow != 500 {
		t.Fatalf("clears %+v", h.clears)
	}
	if got, _ := h.store.Tripped(h.session); got != nil {
		t.Errorf("trip still in the store: %+v", got)
	}
	// 1400 of 1500.5 spent: one more goes over.
	if trip := h.call(body(5), 200, answer(priced, 200, 0)); trip != nil {
		t.Fatal(trip)
	}
	if trip := h.call(body(6), 200, answer(priced, 1, 0)); trip == nil {
		t.Fatal("allowance didn't run out")
	}
	limit := 10_000.0
	clear(&limit, nil)
	if trip := h.call(body(7), 200, answer(priced, 1, 0)); trip != nil {
		t.Fatalf("new limit: %+v", trip)
	}
	if len(h.trips) != 2 || len(h.clears) != 2 {
		t.Errorf("trips %d clears %d", len(h.trips), len(h.clears))
	}
	n := h.clears[1].Notice(h.trips[1])
	if n.Code != event.NoticeBreakerCleared || n.Breaker.NewLimit == nil || *n.Breaker.NewLimit != 10_000 || n.Breaker.By != "pat" {
		t.Errorf("notice %+v", n)
	}
}

func TestClearingTheLoopStartsItsCountAgain(t *testing.T) {
	h := newHarness(t, Limits{})
	for range LoopRepeats - 1 {
		h.call(body(1), 200, answer(priced, 1, 1))
	}
	if trip := h.call(body(1), 200, answer(priced, 1, 1)); trip == nil {
		t.Fatal("no loop")
	}
	one := 1.0
	if err := h.store.Clear(Clearance{ID: "x", Session: h.session, Cap: CapLoop, Allow: &one, By: "pat"}); err != nil {
		t.Fatal(err)
	}
	if trip := h.call(body(1), 200, answer(priced, 1, 1)); trip != nil {
		t.Fatalf("still a loop: %+v", trip)
	}
}

func TestWatchStopsOnceATripIsFinal(t *testing.T) {
	h := newHarness(t, Limits{SessionMinutes: 1})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := make(chan Trip, 1)
	go h.b.Watch(ctx, time.Millisecond, StopAfter, func(t Trip) { stopped <- t })
	h.clock.add(time.Minute) // trips
	deadline := time.After(5 * time.Second)
	for h.b.Tripped() == nil {
		select {
		case <-deadline:
			t.Fatal("never tripped")
		case <-time.After(time.Millisecond):
		}
	}
	select {
	case <-stopped:
		t.Fatal("stopped before a person had time to clear it")
	case <-time.After(20 * time.Millisecond):
	}
	h.clock.add(StopAfter)
	select {
	case got := <-stopped:
		if got.Cap != CapSessionMinutes {
			t.Errorf("%+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("not stopped")
	}
}

func TestStoreNamesAnyIDSafely(t *testing.T) {
	s := OpenStore(t.TempDir())
	for _, id := range []string{"../escape", "a/b", "", ".hidden"} {
		if err := s.Trip(Trip{Session: id, Cap: CapLoop}); err != nil {
			t.Fatalf("%q: %v", id, err)
		}
		got, err := s.Tripped(id)
		if err != nil || got == nil || got.Session != id {
			t.Errorf("%q: %+v %v", id, got, err)
		}
	}
	trips, _ := s.Trips()
	if len(trips) != 4 {
		t.Errorf("%d trips", len(trips))
	}
}

func TestDayLedgerSkipsAHalfWrittenLine(t *testing.T) {
	dir := t.TempDir()
	d := OpenDay(dir)
	if err := d.Add(Entry{At: start, Session: "a", Kind: KindWrapped, Spend: ledger.Spend{Tokens: 5}}); err != nil {
		t.Fatal(err)
	}
	line, _ := json.Marshal(Entry{AtMs: start.UnixMilli(), Session: "b", Kind: KindWrapped, Spend: ledger.Spend{Tokens: 7}})
	appendRaw(t, filepath.Join(dir, DayOf(start)+".jsonl"), line[:10])
	if got, _ := d.Today(start, ""); got.Tokens != 5 {
		t.Fatalf("%+v", got)
	}
	appendRaw(t, filepath.Join(dir, DayOf(start)+".jsonl"), append(line[10:], '\n'))
	if got, _ := d.Today(start, ""); got.Tokens != 12 {
		t.Fatalf("after the rest: %+v", got)
	}
}

// A day's spending that can't be read can't show there's room under a day cap, in
// dollars as in tokens.
func TestADayThatCantBeReadTripsTheDayCap(t *testing.T) {
	notDir := filepath.Join(t.TempDir(), "spend")
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, l := range []Limits{{DayDollars: 5}, {DayTokens: 1000}} {
		h := newHarness(t, l, func(c *Config) { c.Day = OpenDay(notDir) })
		_, trip := h.b.Admit(Request{Model: priced, Body: []byte(body(1))})
		if trip == nil || !strings.Contains(trip.Text, "can't be read") {
			t.Fatalf("%+v: got %+v", l, trip)
		}
	}
}
