package main

import (
	"bytes"
	"context"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// A child a route sent to a cheaper model shows in the report with what it cost,
// what its usage would have cost on its parent's model, and the difference.
func TestReportShowsWhatARouteSaved(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "sessions")
	store := sessionlog.NewStore(root)
	ctx := context.Background()
	meta := event.SessionMeta{ID: "ses_child", Kind: "native", Model: "claude-sonnet-4-6",
		Parent: &event.ParentRef{Session: "ses_parent", ToolCallID: "call_1"}, CreatedAtMs: 1}
	log, lease, err := store.Create(ctx, meta)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	defer lease.Release()
	n := func(v int64) *int64 { return &v }
	for _, item := range []event.Item{
		{ID: "routed", Body: event.Notice{Level: "info", Code: event.NoticeRouted, Text: "routed",
			Route: &event.Route{Segment: "child", From: "claude-opus-5-5", To: "claude-sonnet-4-6", Receipt: "abcdef0123456789", Evidence: "receipt abcdef012345"}}},
		{ID: "mc:1", Body: event.ModelCall{Model: "claude-sonnet-4-6", Status: 200, ProjectionVersion: 1, ThreadKind: event.ThreadMain}},
		{ID: event.UsageItemID("mc:1"), Body: event.Usage{Scope: "model_call", Models: []event.ModelUsage{{
			Provider: "anthropic", Model: "claude-sonnet-4-6",
			InputTokens: n(1_000_000), OutputTokens: n(200_000), CacheReadTokens: n(0), CacheWriteTokens: n(0)}}}},
	} {
		item.Version = event.Version
		if _, err := log.Append(ctx, lease.Epoch(), item); err != nil {
			t.Fatal(err)
		}
	}

	prices := ledger.DefaultPrices()
	doc, err := buildReport(ctx, root, reportArgs{session: "ses_child", json: true}, time.Now().UTC(), prices)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Sessions) != 1 || doc.Sessions[0].Routing == nil || doc.Routed == nil {
		t.Fatalf("no routing in the report: %+v", doc)
	}
	r := doc.Sessions[0].Routing
	entries, err := store.Peek(ctx, "ses_child", 0)
	if err != nil {
		t.Fatal(err)
	}
	rows := ledger.FromLog(entries)
	actual := *prices.Cost(rows[0]).Effective
	asOpus := rows[0]
	asOpus.Model = "claude-opus-5-5"
	would := *prices.Cost(asOpus).Effective
	if r.Calls != 1 || !r.Complete || r.SavedUSD == nil || math.Abs(*r.SavedUSD-(would-actual)) > 1e-9 || *r.SavedUSD <= 0 ||
		r.Receipt != "abcdef0123456789" || r.From != "claude-opus-5-5" {
		t.Fatalf("routing = %+v (saved want %v)", r, would-actual)
	}
	if doc.Routed.Sessions != 1 || doc.Routed.SavedUSD == nil || *doc.Routed.SavedUSD != *r.SavedUSD || !doc.Routed.Complete {
		t.Fatalf("routed total = %+v", doc.Routed)
	}

	var out, diag bytes.Buffer
	if err := printReport(&out, &diag, doc, false); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"routed: claude-sonnet-4-6 instead of claude-opus-5-5", "receipt abcdef012345", "Routes saved $"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("text report lacks %q:\n%s", want, out.String())
		}
	}
}
