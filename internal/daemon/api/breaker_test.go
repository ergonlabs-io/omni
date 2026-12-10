package api

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/breaker"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/loop"
)

// breakerSessions is budgetSessions with a day ledger and a trip store.
func breakerSessions(t *testing.T) (*harness, event.SessionMeta, func(Budget), *breaker.Day, *breaker.Store) {
	t.Helper()
	h, meta, set := budgetSessions(t)
	dir := t.TempDir()
	day, store := breaker.OpenDay(filepath.Join(dir, "spend")), breaker.OpenStore(filepath.Join(dir, "breakers"))
	h.srv.cfg.Spend, h.srv.cfg.Breakers = day, store
	return h, meta, set, day, store
}

// A day's limit covers wrapped agents, whose proxies put their calls in the day
// ledger. Native calls are there too, for those proxies, and count once: from the
// logs here, from the ledger there.
func TestADayCountsEveryCallOnce(t *testing.T) {
	h, meta, set, day, _ := breakerSessions(t)
	ctx := context.Background()
	now := h.srv.now()
	h.seed(meta.ID, spent(pricedModel, 600))
	(&nest{s: h.srv, id: meta.ID}).Charged(ctx, spent(pricedModel, 600))
	if err := day.Add(breaker.Entry{At: now, Session: "2026-11-05T10-00-00-claude", Kind: breaker.KindWrapped, Spend: ledger.Spend{Tokens: 500}}); err != nil {
		t.Fatal(err)
	}

	set(Budget{DayTokens: 1101})
	if err := h.srv.admit(ctx, meta, admitCall); err != nil {
		t.Fatalf("1100 of 1101: %v", err)
	}
	set(Budget{DayTokens: 1100})
	budgetRefusal(t, h.srv.admit(ctx, meta, admitCall), "budget.day_max_tokens")

	// A wrapped agent's breaker sees the same day.
	b := breaker.New(breaker.Config{Session: "w", Kind: breaker.KindWrapped, Limits: breaker.Limits{DayTokens: 1100}, Day: day})
	if _, trip := b.Admit(breaker.Request{Model: pricedModel, Body: []byte(`{"a":1}`)}); trip == nil || *trip.Value != 1100 {
		t.Fatalf("wrapped side: %+v", trip)
	}
}

// What a native call spent goes in the day as the fold counts it, which is the rule a
// wrapped agent's proxy counts by.
func TestNativeAndWrappedCountAlike(t *testing.T) {
	h, meta, _, day, _ := breakerSessions(t)
	ctx := context.Background()
	in, out, read, write := int64(12_000), int64(3_000), int64(90_000), int64(4_000)
	u := event.Usage{Scope: loop.ModelCallScope, Models: []event.ModelUsage{{Provider: "anthropic", Model: pricedModel,
		InputTokens: &in, OutputTokens: &out, CacheReadTokens: &read, CacheWriteTokens: &write}}}
	(&nest{s: h.srv, id: meta.ID}).Charged(ctx, u)
	got, err := day.Today(h.srv.now(), breaker.KindNative)
	if err != nil {
		t.Fatal(err)
	}
	native := usageSpend(u, h.srv.now())
	if got.Tokens != loop.Spend(u) || got.Tokens != native.Tokens || got.Dollars != native.Dollars || got.Tokens != 12_000+3_000+4_000+9_000 {
		t.Fatalf("day %+v, fold %+v, loop %d", got, native, loop.Spend(u))
	}
	// The same usage through a proxy's breaker.
	resp := ledger.Response{Model: pricedModel, Tokens: ledger.Tokens{Uncached: &in, Output: &out, CacheRead: &read, CacheWrite: &write}}
	b := breaker.New(breaker.Config{Session: "w", Kind: breaker.KindWrapped})
	ticket, _ := b.Admit(breaker.Request{Model: pricedModel, Body: []byte(`{}`)})
	ticket.Done(200, resp, ledger.ProviderAnthropic)
	if w := b.Spent(); w.Tokens != got.Tokens || w.Dollars != got.Dollars {
		t.Errorf("wrapped %+v, native %+v", w, got)
	}
}

// A native tree's trip is kept under its top, for the CLI, with the cap its notice
// names. A person's clearance lets the tree go on, and goes on the log.
func TestANativeTripIsKeptAndAPersonClearsIt(t *testing.T) {
	h, meta, set, _, store := breakerSessions(t)
	ctx := context.Background()
	h.seed(meta.ID, spent(pricedModel, 1000), announce("kid"))
	h.newChild(meta.ID, "kid", spent(pricedModel, 200))
	set(Budget{SessionTokens: 1000})

	kid := &nest{s: h.srv, id: "kid"}
	err := kid.Admit(ctx)
	var limit *loop.LimitError
	if !errors.As(err, &limit) || limit.Breaker == nil || limit.Breaker.Cap != breaker.CapSessionTokens || *limit.Breaker.Value != 1200 {
		t.Fatalf("admit = %v", err)
	}
	trip, err := store.Tripped(string(meta.ID))
	if err != nil || trip == nil || trip.Kind != breaker.KindNative || trip.Limit != 1000 {
		t.Fatalf("trip %+v %v", trip, err)
	}

	// Not enough room: still refused, and nothing is said to have cleared it.
	small := 100.0
	if err := store.Clear(breaker.Clearance{ID: "1", Session: string(meta.ID), Cap: breaker.CapSessionTokens, Allow: &small, At: time.Now(), By: "pat"}); err != nil {
		t.Fatal(err)
	}
	budgetRefusal(t, (&nest{s: h.srv, id: meta.ID}).Admit(ctx), "budget.session_max_tokens")

	more := 500.0
	if err := store.Clear(breaker.Clearance{ID: "2", Session: string(meta.ID), Cap: breaker.CapSessionTokens, Allow: &more, At: time.Now(), By: "pat"}); err != nil {
		t.Fatal(err)
	}
	if err := (&nest{s: h.srv, id: meta.ID}).Admit(ctx); err != nil {
		t.Fatalf("cleared: %v", err)
	}
	if trip, _ := store.Tripped(string(meta.ID)); trip != nil {
		t.Errorf("trip kept: %+v", trip)
	}
	entries, err := h.srv.cfg.Sessions.Open(ctx, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer entries.Close()
	all, err := entries.Read(ctx, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	var cleared []event.Notice
	for _, e := range all {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == event.NoticeBreakerCleared {
			cleared = append(cleared, n)
		}
	}
	if len(cleared) != 1 || cleared[0].Breaker.Allow == nil || *cleared[0].Breaker.Allow != 500 || cleared[0].Breaker.By != "pat" {
		t.Fatalf("cleared %+v", cleared)
	}
	// The allowance is the tree's: the child goes on too, until it is spent.
	if err := kid.Admit(ctx); err != nil {
		t.Errorf("kid: %v", err)
	}
}

// A switch to a model with no price is refused under a dollar cap, unless a person
// has since lifted that cap for the tree, as a call would be let through.
func TestASwitchGoesByWhatAPersonCleared(t *testing.T) {
	h, meta, set, _, store := breakerSessions(t)
	ctx := context.Background()
	set(Budget{SessionDollars: 5})
	switched := meta
	switched.Model = "claude-nobody-prices-this"
	if err := h.srv.admit(ctx, switched, admitSwitch); err == nil {
		t.Fatal("an unpriced model was let in under a dollar cap")
	}
	none := 0.0
	if err := store.Clear(breaker.Clearance{ID: "1", Session: string(meta.ID), Cap: breaker.CapSessionDollars, Limit: &none, At: time.Now(), By: "pat"}); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.admit(ctx, switched, admitSwitch); err != nil {
		t.Fatalf("after the cap was lifted: %v", err)
	}
}
