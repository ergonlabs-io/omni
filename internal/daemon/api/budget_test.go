package api

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
)

const pricedModel = "claude-haiku-5-5" // a tenth of a dollar for a million tokens of input

func spent(model string, input int64) event.Usage {
	return event.Usage{Scope: loop.ModelCallScope, Models: []event.ModelUsage{{Model: model, InputTokens: &input}}}
}

// budgetSessions is a daemon with a stopped writer, ready for logs to be seeded, and
// one session on a priced model.
func budgetSessions(t *testing.T) (*harness, event.SessionMeta, func(Budget)) {
	t.Helper()
	h := newNativeHarness(t, newFakeNative())
	c := h.client("a")
	s := h.session(c, "s")
	meta, err := h.store.Get(context.Background(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	meta.Model = pricedModel
	return h, meta, func(b Budget) {
		h.srv.cfg.Budget = func(event.ProjectID) (Budget, error) { return b, nil }
	}
}

func budgetRefusal(t *testing.T, err error, want string) {
	t.Helper()
	var limit *loop.LimitError
	if !errors.As(err, &limit) || limit.Limit != loop.LimitBudget || !strings.Contains(limit.Text, want) {
		t.Fatalf("admit = %v, want a budget's refusal naming %q", err, want)
	}
}

// Unlike a tree's limits, a budget stops the top session, and it counts everything the
// session has spent, whether or not it has children.
func TestABudgetStopsTheTopSession(t *testing.T) {
	h, meta, set := budgetSessions(t)
	ctx := context.Background()
	h.seed(meta.ID, spent(pricedModel, 1000))

	set(Budget{SessionTokens: 1001})
	if err := h.srv.admit(ctx, meta, admitCall); err != nil {
		t.Fatalf("under the limit: %v", err)
	}
	set(Budget{SessionTokens: 1000})
	budgetRefusal(t, h.srv.admit(ctx, meta, admitCall), "budget.session_max_tokens")
	budgetRefusal(t, h.srv.admit(ctx, meta, admitSpawn), "budget.session_max_tokens")

	set(Budget{SessionDollars: 0.0002})
	if err := h.srv.admit(ctx, meta, admitCall); err != nil {
		t.Fatalf("under the limit: %v", err)
	}
	set(Budget{SessionDollars: 0.00005})
	budgetRefusal(t, h.srv.admit(ctx, meta, admitCall), "budget.session_max_dollars")
}

// A session's budget is what starting it cost, so a child spends it too, and starting
// children is no way round it. A detached or finished child still counts.
func TestASessionsBudgetCoversItsTree(t *testing.T) {
	h, meta, set := budgetSessions(t)
	ctx := context.Background()
	h.seed(meta.ID, spent(pricedModel, 60), announce("kid"))
	h.newChild(meta.ID, "kid", spent(pricedModel, 30), announce("grandkid"))
	h.newChild("kid", "grandkid", spent(pricedModel, 20))
	kid, err := h.store.Get(ctx, "kid")
	if err != nil {
		t.Fatal(err)
	}
	kid.Model = pricedModel

	set(Budget{SessionTokens: 111})
	if err := h.srv.admit(ctx, kid, admitCall); err != nil {
		t.Fatalf("under the limit: %v", err)
	}
	set(Budget{SessionTokens: 110})
	budgetRefusal(t, h.srv.admit(ctx, meta, admitCall), "this session")
	budgetRefusal(t, h.srv.admit(ctx, kid, admitCall), "this session")
}

func TestADaysBudgetCoversEveryNativeSessionForADay(t *testing.T) {
	h, meta, set := budgetSessions(t)
	ctx := context.Background()
	c := h.client("b")
	other := h.session(c, "other")
	h.seed(meta.ID, spent(pricedModel, 600))
	h.seed(other.ID, spent(pricedModel, 500))

	wrapped := event.SessionMeta{ID: "ses_wrapped", Kind: "claude", Model: pricedModel}
	l, lease, err := h.store.Create(ctx, wrapped)
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	lease.Release()
	h.seed(wrapped.ID, spent(pricedModel, 100000))

	set(Budget{DayTokens: 1101})
	if err := h.srv.admit(ctx, meta, admitCall); err != nil {
		t.Fatalf("under the limit, counting only native sessions: %v", err)
	}
	set(Budget{DayTokens: 1100})
	budgetRefusal(t, h.srv.admit(ctx, meta, admitCall), "budget.day_max_tokens")
	set(Budget{DayDollars: 0.0001})
	budgetRefusal(t, h.srv.admit(ctx, meta, admitCall), "budget.day_max_dollars")

	// Nothing today has spent yesterday's money.
	h.srv.now = func() time.Time { return time.Now().AddDate(0, 0, 1) }
	set(Budget{DayTokens: 1100, DayDollars: 0.0001})
	if err := h.srv.admit(ctx, meta, admitCall); err != nil {
		t.Fatalf("a new day is still over: %v", err)
	}
	// A session's own budget has no such thing as a new day.
	set(Budget{SessionTokens: 600})
	budgetRefusal(t, h.srv.admit(ctx, meta, admitCall), "budget.session_max_tokens")
}

// A dollar budget covers what omni can price. A model with no price isn't refused
// for it: a person can't act on that refusal.
func TestADollarBudgetLetsAModelWithNoPriceRun(t *testing.T) {
	h, meta, set := budgetSessions(t)
	ctx := context.Background()
	meta.Model = "qwen-local"
	for _, b := range []Budget{{SessionDollars: 100}, {DayDollars: 100}} {
		set(b)
		if err := h.srv.admit(ctx, meta, admitCall); err != nil {
			t.Fatalf("%+v: %v", b, err)
		}
	}
	set(Budget{SessionTokens: 100, DayTokens: 100})
	if err := h.srv.admit(ctx, meta, admitCall); err != nil {
		t.Fatalf("tokens don't need a price: %v", err)
	}
}

// Calls to a model with no price add nothing to a dollar budget and don't stop it.
// Calls that reported no tokens still stop a token budget.
func TestSpendingThatCantBeMeasuredStopsTheBudgetThatNeedsIt(t *testing.T) {
	h, meta, set := budgetSessions(t)
	ctx := context.Background()
	h.seed(meta.ID, spent("qwen-local", 10))

	for _, b := range []Budget{{SessionDollars: 100}, {DayDollars: 100}} {
		set(b)
		if err := h.srv.admit(ctx, meta, admitCall); err != nil {
			t.Fatalf("%+v: %v", b, err)
		}
	}
	set(Budget{SessionTokens: 100, DayTokens: 100})
	if err := h.srv.admit(ctx, meta, admitCall); err != nil {
		t.Fatalf("its tokens are known: %v", err)
	}

	h.seed(meta.ID, event.Usage{Scope: loop.ModelCallScope, Models: []event.ModelUsage{{Model: pricedModel}}})
	for _, b := range []Budget{{SessionTokens: 100}, {DayTokens: 100}} {
		set(b)
		budgetRefusal(t, h.srv.admit(ctx, meta, admitCall), "reported no tokens")
	}
}

func TestABudgetThatCantBeReadStopsSessions(t *testing.T) {
	h, meta, set := budgetSessions(t)
	ctx := context.Background()
	h.srv.cfg.Budget = func(event.ProjectID) (Budget, error) { return Budget{}, errors.New("line 3: not TOML") }
	budgetRefusal(t, h.srv.admit(ctx, meta, admitCall), "can't be read")
	set(Budget{Broken: "budget.day_max_dollars"})
	budgetRefusal(t, h.srv.admit(ctx, meta, admitCall), "budget.day_max_dollars")
}

// Nothing is set, so a top session costs a model call what it always did.
func TestNoBudgetReadsNothing(t *testing.T) {
	h, meta, set := budgetSessions(t)
	set(Budget{})
	sums := h.srv.sums
	defer func() { h.srv.sums = sums }()
	h.srv.sums = nil // reading a log would panic
	if err := h.srv.admit(context.Background(), meta, admitCall); err != nil {
		t.Fatal(err)
	}
}

func TestSpendingIsPricedFromTheTable(t *testing.T) {
	f := foldOf([]event.Entry{
		{Seq: 1, EmittedAtMs: time.Now().UnixMilli(), Item: event.Item{ID: "a", Body: spent(pricedModel, 10_000)}},
		{Seq: 2, EmittedAtMs: time.Now().UnixMilli(), Item: event.Item{ID: "b", Body: spent("qwen-local", 5)}},
		{Seq: 3, EmittedAtMs: time.Now().UnixMilli(), Item: event.Item{ID: "c", Body: event.Usage{Scope: "tool_schema"}}},
	})
	got := f.days[dayOf(time.Now())]
	if math.Abs(got.Dollars-0.001) > 1e-9 || got.Unpriced != 1 || got.Tokens != 10_005 || got.Uncounted != 0 {
		t.Fatalf("%+v", got)
	}
}

// What a fork copied was spent by its source, which still counts it.
func TestAForkStartsWithNothingSpent(t *testing.T) {
	f := foldOf([]event.Entry{
		{Seq: 1, EmittedAtMs: time.Now().UnixMilli(), Item: event.Item{ID: "a", Body: spent(pricedModel, 100)}},
		{Seq: 2, EmittedAtMs: time.Now().UnixMilli(), Item: event.Item{ID: "b", Body: event.Notice{Code: noticeForked}}},
		{Seq: 3, EmittedAtMs: time.Now().UnixMilli(), Item: event.Item{ID: "c", Body: spent(pricedModel, 7)}},
	})
	if got := f.days[dayOf(time.Now())]; got.Tokens != 7 {
		t.Fatalf("%+v", got)
	}
}

// A view gets its own days, as an update to a summary makes a new one from a view.
func TestAViewDoesntShareItsDays(t *testing.T) {
	f := foldOf([]event.Entry{{Seq: 1, EmittedAtMs: time.Now().UnixMilli(), Item: event.Item{ID: "a", Body: spent(pricedModel, 100)}}})
	v := f.view()
	f.apply(event.Entry{Seq: 2, EmittedAtMs: time.Now().UnixMilli(), Item: event.Item{ID: "b", Body: spent(pricedModel, 7)}})
	if got := v.days[dayOf(time.Now())]; got.Tokens != 100 {
		t.Fatalf("%+v", got)
	}
}
