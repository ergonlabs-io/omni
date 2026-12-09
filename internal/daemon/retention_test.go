package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// fakeSecret is planted and then removed. It's split so a search of this file
// doesn't find it whole, and it has no credential's shape.
const fakeSecret = "omni-fake" + "-planted-secret-7c2e91"

type retentionDaemon struct {
	c     *api.Client
	srv   *api.Server
	home  string
	store sessionlog.Store
	root  string
	blobs *sessionlog.Blobs
	clock *atomic.Int64 // what the daemon thinks is now, in ms
}

func newRetentionDaemon(t *testing.T) retentionDaemon {
	t.Helper()
	return newRetentionDaemonKeeping(t, func() time.Duration { return 30 * 24 * time.Hour })
}

// newRetentionDaemonKeeping is a daemon whose sessions.retention_days is retention,
// or the default if that is nil.
func newRetentionDaemonKeeping(t *testing.T, retention func() time.Duration) retentionDaemon {
	t.Helper()
	home, err := os.MkdirTemp("", "omni-retention")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	root := filepath.Join(home, "sessions")
	d := retentionDaemon{home: home, root: root, blobs: sessionlog.NewBlobs(filepath.Join(home, "blobs"), root), clock: &atomic.Int64{}}
	d.clock.Store(time.Now().UnixMilli())
	native := &Native{}
	d.c, d.store, d.srv = serveNativeServer(t, home, os.Stderr, native, func(cfg *api.Config) {
		cfg.SessionFiles = root
		cfg.Blobs = d.blobs
		cfg.Checkpoints = native
		cfg.Retention = retention
		cfg.Now = func() time.Time { return time.UnixMilli(d.clock.Load()) }
	})
	return d
}

// session makes a session with one entry and lets go of it, unless keep says to hold
// on, in which case it returns the lease.
func (d retentionDaemon) session(t *testing.T, meta event.SessionMeta, keep bool, items ...event.Item) sessionlog.Lease {
	t.Helper()
	l, lease, err := d.store.Create(ctx(t), meta)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) == 0 {
		items = []event.Item{{ID: "itm_hello", Body: event.UserMessage{Source: event.SourceHuman, Content: []event.Part{{Type: event.PartText, Text: "hello"}}}}}
	}
	for _, it := range items {
		if _, err := l.Append(ctx(t), lease.Epoch(), it); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if keep {
		return lease
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	return nil
}

// fresh is a session whose log was written at the daemon's clock, so it counts as new
// activity after the clock has been moved on.
func (d retentionDaemon) fresh(t *testing.T, id event.SessionID) {
	t.Helper()
	store := sessionlog.NewStoreClock(d.root, func() time.Time { return time.UnixMilli(d.clock.Load()) })
	l, lease, err := store.Create(ctx(t), nativeMeta(id))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Append(ctx(t), lease.Epoch(), ended()); err != nil {
		t.Fatal(err)
	}
	l.Close()
	lease.Release()
}

func ended() event.Item {
	return event.Item{ID: "itm_end", Body: event.Result{Status: "completed", Summary: "done"}}
}

func (d retentionDaemon) gone(id event.SessionID) bool {
	_, err := os.Stat(filepath.Join(d.root, string(id)))
	return errors.Is(err, os.ErrNotExist)
}

func TestGCRemovesFinishedTreesPastRetention(t *testing.T) {
	d := newRetentionDaemon(t)
	native := func(id event.SessionID) event.SessionMeta { return event.SessionMeta{ID: id, Kind: "native"} }

	d.session(t, native("ses_old"), false)
	d.session(t, event.SessionMeta{ID: "ses_old_child", Kind: "native", Parent: &event.ParentRef{Session: "ses_old"}}, false)
	// A wrapped session whose writer is gone without ending it: recovery's.
	d.session(t, event.SessionMeta{ID: "ses_unended", Kind: "claude"}, false)
	// One something still holds.
	lease := d.session(t, native("ses_held"), true)
	defer lease.Release()
	// A tree whose child is still in use goes nowhere.
	d.session(t, native("ses_parent"), false)

	oldRef, err := d.blobs.Put("ses_old", strings.NewReader("old content"))
	if err != nil {
		t.Fatal(err)
	}
	keptRef, err := d.blobs.Put("ses_unended", strings.NewReader("kept content"))
	if err != nil {
		t.Fatal(err)
	}
	// Blobs and checkpoints are old enough to go too.
	longAgo := time.Now().Add(-90 * 24 * time.Hour)
	filepath.WalkDir(filepath.Join(filepath.Dir(d.root), "blobs"), func(p string, _ fs.DirEntry, _ error) error {
		os.Chtimes(p, longAgo, longAgo)
		return nil
	})
	// Today nothing is past retention, and nothing is reported.
	got := nativeCall[api.GCResult](t, d.c, "session.gc", api.GCParams{})
	if len(got.Removed) != 0 || len(got.Skipped) != 0 || got.Blobs != 0 {
		t.Fatalf("today: %+v", got)
	}
	stale := filepath.Join(d.root, "ses_unended", checkpointsDir, "refs", "checkpoints")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(stale, longAgo, longAgo)

	d.clock.Add((31 * 24 * time.Hour).Milliseconds())
	d.session(t, event.SessionMeta{ID: "ses_new_child", Kind: "native", Parent: &event.ParentRef{Session: "ses_parent"}, CreatedAtMs: d.clock.Load()}, false,
		event.Item{ID: "itm_x", Body: event.UserMessage{Source: event.SourceHuman, Content: []event.Part{{Type: event.PartText, Text: "x"}}}})
	// The child's entry is stamped by the real clock: move the daemon's back to just
	// past that, so the child is new and its parent old.
	d.clock.Store(time.Now().Add(31 * 24 * time.Hour).UnixMilli())

	dry := nativeCall[api.GCResult](t, d.c, "session.gc", api.GCParams{DryRun: true})
	if !slices.Equal(dry.Removed, []event.SessionID{"ses_old", "ses_held"}) {
		t.Errorf("dry run would remove %v", dry.Removed)
	}
	if d.gone("ses_old") {
		t.Fatal("a dry run removed something")
	}

	got = nativeCall[api.GCResult](t, d.c, "session.gc", api.GCParams{})
	if !slices.Equal(got.Removed, []event.SessionID{"ses_old"}) {
		t.Errorf("removed %v", got.Removed)
	}
	reasons := map[event.SessionID]string{}
	for _, s := range got.Skipped {
		reasons[s.SessionID] = s.Reason
	}
	if !strings.Contains(reasons["ses_unended"], "recovery") || reasons["ses_held"] != "in use" || len(reasons) != 2 {
		t.Errorf("skipped %+v", got.Skipped)
	}
	for _, id := range []event.SessionID{"ses_old", "ses_old_child"} {
		if !d.gone(id) {
			t.Errorf("%s is still there", id)
		}
	}
	for _, id := range []event.SessionID{"ses_unended", "ses_held", "ses_parent", "ses_new_child"} {
		if d.gone(id) {
			t.Errorf("%s was removed", id)
		}
	}
	if got.Checkpoints != 1 || got.Blobs != 1 {
		t.Errorf("checkpoints %d, blobs %d", got.Checkpoints, got.Blobs)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the stale checkpoint store is still there: %v", err)
	}
	if r, err := d.blobs.Get("ses_unended", keptRef); err != nil {
		t.Errorf("a kept session lost its blob: %v", err)
	} else {
		r.Close()
	}
	_ = oldRef

	// A run with a shorter retention takes what this one kept for being too new.
	if code := refusal(t, d.c, "session.gc", api.GCParams{OlderThanDays: -1}); code != api.CodeInvalidParams {
		t.Errorf("negative days: %s", code)
	}
}

func TestScrubRemovesASecretFromEverythingASessionKeeps(t *testing.T) {
	d := newRetentionDaemon(t)
	id := event.SessionID("ses_leaky")
	dir := filepath.Join(d.root, string(id))

	l, lease, err := d.store.Create(ctx(t), event.SessionMeta{ID: id, Kind: "native"})
	if err != nil {
		t.Fatal(err)
	}
	requests := sessionlog.OpenRequests(dir)
	leaky, err := requests.PutRequest("main", []byte(`{"messages":[{"role":"user","content":"use `+fakeSecret+` please"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	clean, err := requests.PutRequest("side", []byte(`{"messages":[{"role":"user","content":"nothing to see"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	output, _ := json.Marshal("the key is \"" + fakeSecret + "\"")
	items := []event.Item{
		{ID: "itm_prompt", Body: event.UserMessage{Source: event.SourceHuman, Content: []event.Part{{Type: event.PartText, Text: fakeSecret + " is the key"}}}},
		{ID: "itm_tool", Body: event.ToolCall{ToolCallID: "tc_1", Tool: "bash", ToolKind: event.ToolKindExecute, Title: "env", Status: event.ToolCompleted, RawOutput: output}},
		{ID: "itm_call", Body: event.ModelCall{Model: "m", ThreadID: "main", ThreadKind: event.ThreadMain, BodyRef: leaky, ResponseRef: "001.response.sse", Status: 200}},
		{ID: "itm_side", Body: event.ModelCall{Model: "m", ThreadID: "side", ThreadKind: event.ThreadSide, BodyRef: clean, Status: 200}},
		{ID: "itm_reply", Body: event.AssistantMessage{Content: []event.Part{{Type: event.PartText, Text: "done"}}}},
	}
	for _, it := range items {
		if _, err := l.Append(ctx(t), lease.Epoch(), it); err != nil {
			t.Fatal(err)
		}
	}
	l.Close()
	lease.Release()
	for name, body := range map[string]string{
		"001.response.sse":     "data: {\"text\":\"" + fakeSecret[:9] + "\"}\ndata: {\"text\":\"" + fakeSecret[9:] + "\"}\n",
		"tasks/t1.out":         "printed " + fakeSecret,
		"attachments/a1/notes": fakeSecret,
		"exchanges.jsonl":      `{"url":"x?k=` + fakeSecret + `"}`,
		"tasks/t2.out":         "nothing here",
		"checkpoints/HEAD":     "a store",
		"captures/abc":         "a page showing " + fakeSecret,
	} {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	leakyBlob, err := d.blobs.Put(id, strings.NewReader("a screenshot of "+fakeSecret))
	if err != nil {
		t.Fatal(err)
	}
	cleanBlob, err := d.blobs.Put(id, strings.NewReader("a screenshot of nothing"))
	if err != nil {
		t.Fatal(err)
	}
	before := nativeCall[api.SessionResult](t, d.c, "session.get", api.SessionRef{SessionID: id}).Session
	if !strings.Contains(before.Title.Text, fakeSecret) {
		t.Fatalf("the title should start out with it: %q", before.Title.Text)
	}

	if code := refusal(t, d.c, "session.scrub", api.ScrubParams{SessionID: id, Secret: "short"}); code != api.CodeInvalidParams {
		t.Errorf("a short secret: %s", code)
	}
	held, err := d.store.Acquire(ctx(t), id)
	if err != nil {
		t.Fatal(err)
	}
	if code := refusal(t, d.c, "session.scrub", api.ScrubParams{SessionID: id, Secret: fakeSecret}); code != api.CodeSessionBusy {
		t.Errorf("a held session: %s", code)
	}
	held.Release()

	got := nativeCall[api.ScrubResult](t, d.c, "session.scrub", api.ScrubParams{SessionID: id, Secret: fakeSecret})
	if !slices.Equal(got.Tombstoned, []uint64{1, 2}) || len(got.NoRoom) != 0 {
		t.Errorf("tombstoned %v, no room %v", got.Tombstoned, got.NoRoom)
	}
	wantRemoved := []string{"001.response.sse", "attachments/a1/notes", "captures/abc", "requests/main.delta", "tasks/t1.out"}
	if !slices.Equal(got.Removed, wantRemoved) || !slices.Equal(got.StillHeld, []string{"exchanges.jsonl"}) {
		t.Errorf("removed %v, still held %v", got.Removed, got.StillHeld)
	}
	if !got.CheckpointsRemoved || got.Blobs != 1 {
		t.Errorf("checkpoints %v, blobs %d", got.CheckpointsRemoved, got.Blobs)
	}

	err = filepath.WalkDir(filepath.Dir(d.root), func(p string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() || filepath.Base(p) == "exchanges.jsonl" {
			return err
		}
		b, err := os.ReadFile(p)
		if bytes.Contains(b, []byte(fakeSecret)) {
			t.Errorf("%s still holds it", p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "checkpoints")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the checkpoint store is still there: %v", err)
	}
	for _, f := range []string{"tasks/t2.out", "requests/side.delta"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("%s went: %v", f, err)
		}
	}
	if r, err := d.blobs.Get(id, cleanBlob); err != nil {
		t.Errorf("the clean blob went: %v", err)
	} else {
		r.Close()
	}
	if _, err := d.blobs.Get(id, leakyBlob); !errors.Is(err, sessionlog.ErrNoBlob) {
		t.Errorf("the leaky blob: %v", err)
	}

	// The log reads, with every seq where it was, and what the daemon shows of it has
	// lost it too.
	entries, err := d.store.Peek(ctx(t), id, 0)
	if err != nil || len(entries) != len(items) {
		t.Fatalf("%d entries, %v", len(entries), err)
	}
	for i, e := range entries {
		if e.Seq != uint64(i+1) || e.Item.ID != items[i].ID {
			t.Errorf("entry %d: seq %d, id %s", i, e.Seq, e.Item.ID)
		}
	}
	after := nativeCall[api.SessionResult](t, d.c, "session.get", api.SessionRef{SessionID: id}).Session
	if strings.Contains(after.Title.Text, fakeSecret) || after.LastSeq != before.LastSeq {
		t.Errorf("after: title %q, last seq %d", after.Title.Text, after.LastSeq)
	}

	// Again, and there's nothing left to find but what it said it couldn't remove.
	again := nativeCall[api.ScrubResult](t, d.c, "session.scrub", api.ScrubParams{SessionID: id, Secret: fakeSecret})
	if len(again.Tombstoned) != 0 || len(again.Removed) != 0 || !slices.Equal(again.StillHeld, []string{"exchanges.jsonl"}) {
		t.Errorf("again: %+v", again)
	}
}

func ctx(t *testing.T) context.Context { return t.Context() }
