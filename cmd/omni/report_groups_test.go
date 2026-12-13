package main

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

func TestReportPeerAndTreeRollups(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "sessions")
	store := sessionlog.NewStore(root)
	ctx := context.Background()
	create := func(meta event.SessionMeta, items ...event.Item) {
		t.Helper()
		meta.Kind = "native"
		log, lease, err := store.Create(ctx, meta)
		if err != nil {
			t.Fatal(err)
		}
		defer lease.Release()
		defer log.Close()
		for _, item := range items {
			if _, err := log.Append(ctx, lease.Epoch(), item); err != nil {
				t.Fatal(err)
			}
		}
	}
	turn := func(id string) event.Item {
		return event.Item{ID: event.ItemID("start-" + id), TurnID: event.TurnID(id), Body: event.Notice{Code: "turn_started"}}
	}
	call := func(id string) event.Item {
		return event.Item{ID: event.ItemID(id), TurnID: event.TurnID(id), Body: event.ModelCall{ProjectionVersion: 1, Model: "claude-sonnet-4-6", Status: 200}}
	}
	usage := func(id string) event.Item {
		n := func(v int64) *int64 { return &v }
		return event.Item{ID: event.UsageItemID(event.ItemID(id)), TurnID: event.TurnID(id), Body: event.Usage{Scope: "model_call", Models: []event.ModelUsage{{Provider: "anthropic", Model: "claude-sonnet-4-6", InputTokens: n(100), CacheReadTokens: n(0), CacheWriteTokens: n(0), OutputTokens: n(10)}}}}
	}
	create(event.SessionMeta{ID: "owner"},
		event.Item{ID: "ask", Body: event.PeerMessage{From: "friend/project/asker", PeerKey: "SHA256:friend", Type: "ask", Authority: inbox.AuthorityPeer}},
		event.Item{ID: inbox.DeliveryID("ask"), Body: event.UserMessage{Source: event.SourcePeer}},
		turn("remote"), call("remote"), usage("remote"),
		event.Item{ID: "spawn", TurnID: "remote", Body: event.ToolCall{ToolCallID: "spawn-child", Tool: "spawn"}},
		event.Item{ID: "human", Body: event.UserMessage{Source: event.SourceHuman}}, turn("human"), call("human"), usage("human"))
	create(event.SessionMeta{ID: "child", Parent: &event.ParentRef{Session: "owner", ToolCallID: "spawn-child"}}, turn("child"), call("child"), usage("child"),
		event.Item{ID: "child-human", Body: event.UserMessage{Source: event.SourceHuman}}, turn("child-human"), call("child-human"), usage("child-human"))
	create(event.SessionMeta{ID: "grandchild", Parent: &event.ParentRef{Session: "child"}}, turn("grandchild"), call("grandchild"), usage("grandchild"))
	create(event.SessionMeta{ID: "wake", ForkOf: "owner", Role: event.RoleWake, Wake: &event.WakeRef{Peer: "friend", PeerKey: "SHA256:friend"}},
		call("copied"), usage("copied"), event.Item{ID: "forked", Body: event.Notice{Code: event.NoticeForked}}, turn("wake"), call("wake"), usage("wake"))
	create(event.SessionMeta{ID: "unrelated"}, turn("unrelated"), call("unrelated"), usage("unrelated"))
	before := reportSnapshot(t, root)
	now := time.Now().UTC().Add(time.Second)
	var total float64
	for _, by := range []string{"peer", "tree"} {
		a, err := parseReportArgs([]string{"--by=" + by})
		if err != nil {
			t.Fatal(err)
		}
		doc, err := buildReport(ctx, root, a, now, ledger.DefaultPrices())
		if err != nil {
			t.Fatal(err)
		}
		if doc.Total.Calls != 7 || doc.Groups == nil || len(*doc.Groups) != 2 {
			t.Fatalf("%s: %+v", by, doc)
		}
		var sum float64
		for _, group := range *doc.Groups {
			if by == "peer" && group.ID != "SHA256:friend" && group.ID != "local" {
				t.Fatalf("unexpected peer group: %+v", group)
			}
			if by == "tree" && group.ID != "owner" && group.ID != "unrelated" {
				t.Fatalf("unexpected tree group: %+v", group)
			}
			sum += *group.CostUSD
			if by == "peer" && group.ID == "SHA256:friend" && group.Calls != 4 {
				t.Fatalf("peer did not pay for children and wake: %+v", group)
			}
			if by == "tree" && group.ID == "owner" && (group.Calls != 6 || !reflect.DeepEqual(group.Sessions, []string{"child", "grandchild", "owner", "wake"})) {
				t.Fatalf("tree: %+v", group)
			}
		}
		if math.Abs(sum-*doc.Total.CostUSD) > 1e-12 {
			t.Fatalf("group dollars %v != total %v", sum, *doc.Total.CostUSD)
		}
		total = sum
		var out, diag bytes.Buffer
		if err := printReport(&out, &diag, doc, false); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "("+by+")") || by == "peer" && !strings.Contains(out.String(), "local / unattributed") {
			t.Fatal(out.String())
		}
		out.Reset()
		if err := printReport(&out, &diag, doc, true); err != nil {
			t.Fatal(err)
		}
		var decoded reportDocument
		if err := json.Unmarshal(out.Bytes(), &decoded); err != nil || !reflect.DeepEqual(doc, decoded) {
			t.Fatalf("round trip: %v", err)
		}
	}
	if total <= 0 {
		t.Fatal("fixture has no dollars")
	}
	a, _ := parseReportArgs([]string{"--by", "tree", "--session", "own"})
	doc, err := buildReport(ctx, root, a, now, ledger.DefaultPrices())
	if err != nil || doc.Total.Calls != 6 || doc.Since != nil || len(*doc.Groups) != 1 {
		t.Fatalf("selected subtree: %+v %v", doc, err)
	}
	a.session = "child"
	doc, err = buildReport(ctx, root, a, now, ledger.DefaultPrices())
	if err != nil || doc.Total.Calls != 3 || (*doc.Groups)[0].ID != "child" {
		t.Fatalf("child subtree: %+v %v", doc, err)
	}
	a.session, a.since = "", time.Nanosecond
	doc, err = buildReport(ctx, root, a, now, ledger.DefaultPrices())
	if err != nil || doc.Total.Calls != 0 || len(*doc.Groups) != 0 {
		t.Fatalf("window: %+v %v", doc, err)
	}
	if after := reportSnapshot(t, root); !reflect.DeepEqual(before, after) {
		t.Fatal("report modified sessions")
	}
}

func TestReportGroupsRetainUnknownCostsAndNonSessionSources(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "sessions")
	store := sessionlog.NewStore(root)
	for _, meta := range []event.SessionMeta{
		{ID: "missing", Kind: "wrapped:claude", Parent: &event.ParentRef{Session: "owner"}},
		{ID: "generator", Kind: "wrapped:claude"},
	} {
		log, lease, err := store.Create(context.Background(), meta)
		if err != nil {
			t.Fatal(err)
		}
		log.Close()
		lease.Release()
	}
	now := time.Now().UTC()
	row := ledger.Row{Seq: 1, Source: "skill_generator", Model: "unknown-model", Time: now, Tokens: ledger.Tokens{Output: new(int64)}}
	data, _ := json.Marshal(row)
	dir, _ := sessionlog.Dir(root, "generator")
	if err := os.WriteFile(filepath.Join(dir, ledger.RowsFile), append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	rows, err := ledger.ReadRecording(dir)
	if err != nil || len(rows) != 1 || rows[0].Source != "skill_generator" || rows[0].Session != "" {
		t.Fatalf("non-session row lost: %+v %v", rows, err)
	}
	for _, by := range []string{"tree", "peer"} {
		a, _ := parseReportArgs([]string{"--by", by})
		doc, err := buildReport(context.Background(), root, a, now.Add(time.Second), ledger.DefaultPrices())
		if err != nil {
			t.Fatal(err)
		}
		if doc.Total.CostComplete || doc.Total.CostUSD != nil || len(doc.Warnings) != 1 || doc.Groups == nil {
			t.Fatalf("unknown total: %+v", doc)
		}
		for _, group := range *doc.Groups {
			if group.CostComplete || group.CostUSD != nil {
				t.Fatalf("unknown group became free: %+v", group)
			}
			if by == "tree" && group.ID != "owner" && group.ID != "local" {
				t.Fatalf("invented session for non-session source: %+v", group)
			}
		}
	}
}

func TestReportTreeHandlesMissingAncestorsAndCycles(t *testing.T) {
	t.Parallel()
	g := reportGrouping{meta: map[event.SessionID]event.SessionMeta{
		"a": {Parent: &event.ParentRef{Session: "b"}},
		"b": {ForkOf: "a"},
		"c": {ForkOf: "missing"},
	}}
	for _, id := range []event.SessionID{"a", "b"} {
		path := g.lineage(id)
		if path[len(path)-1] != "a" {
			t.Fatalf("cycle root for %s: %v", id, path)
		}
	}
	if got := g.lineage("c"); !reflect.DeepEqual(got, []event.SessionID{"c", "missing"}) {
		t.Fatal(got)
	}
	if got := g.descendants("a"); !reflect.DeepEqual(got, []event.SessionID{"a", "b"}) {
		t.Fatal(got)
	}
}
