//go:build unix

package testenv

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// planted is a fake secret, split so a search of this file doesn't find it whole.
const planted = "omni-fake" + "-crash-secret-5a0d"

const crashAt = "OMNI_TEST_CRASH_AT"

// leakySession writes a native session straight to the store: two entries that hold
// the secret among others that don't, a request that holds it and the response to
// that, with nothing holding the session.
func (e *Env) leakySession(id event.SessionID) {
	e.t.Helper()
	store := sessionlog.NewStore(filepath.Join(e.Home, "sessions"))
	ctx := context.Background()
	l, lease, err := store.Create(ctx, event.SessionMeta{ID: id, Kind: "native"})
	if err != nil {
		e.t.Fatal(err)
	}
	dir := filepath.Join(e.Home, "sessions", string(id))
	ref, err := sessionlog.OpenRequests(dir).PutRequest("main", []byte(`{"messages":["`+planted+`"]}`))
	if err != nil {
		e.t.Fatal(err)
	}
	output, _ := json.Marshal("found " + planted)
	text := func(s string) []event.Part { return []event.Part{{Type: event.PartText, Text: s}} }
	for _, it := range []event.Item{
		{ID: "itm_1", Body: event.UserMessage{Source: event.SourceHuman, Content: text("look around")}},
		{ID: "itm_2", Body: event.ToolCall{ToolCallID: "tc_1", Tool: "bash", ToolKind: event.ToolKindExecute, Title: "env", Status: event.ToolCompleted, RawOutput: output}},
		{ID: "itm_3", Body: event.ModelCall{Model: "m", ThreadID: "main", ThreadKind: event.ThreadMain, BodyRef: ref, ResponseRef: "001.response.sse", Status: 200}},
		{ID: "itm_4", Body: event.AssistantMessage{Content: text("the key is " + planted)}},
		{ID: "itm_5", Body: event.AssistantMessage{Content: text("done")}},
	} {
		if _, err := l.Append(ctx, lease.Epoch(), it); err != nil {
			e.t.Fatal(err)
		}
	}
	l.Close()
	lease.Release()
	half := len(planted) / 2
	sse := "data: {\"t\":\"" + planted[:half] + "\"}\ndata: {\"t\":\"" + planted[half:] + "\"}\n"
	if err := os.WriteFile(filepath.Join(dir, "001.response.sse"), []byte(sse), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

// holding lists the files under dir that still hold the secret, whole or split as the
// response has it.
func holding(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	half := len(planted) / 2
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		b, _ := os.ReadFile(p)
		if bytes.Contains(b, []byte(planted)) || bytes.Contains(b, []byte(planted[half:])) {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, rel)
		}
		return nil
	})
	return out
}

// A daemon killed at any step of removing a secret leaves a log that reads, with every
// entry where it was, and running scrub again finishes the job.
func TestScrubSurvivesADaemonKilledAtEveryStep(t *testing.T) {
	for _, point := range []string{"tombstone.planned", "tombstone.segment", "tombstone.recorded", "scrub.removed:1", "scrub.removed:2"} {
		t.Run(point, func(t *testing.T) {
			e := New(t)
			id := event.SessionID("ses_leaky")
			e.leakySession(id)
			before := e.CheckLog(id)

			daemon := e.ServeWith(crashAt + "=" + point)
			out, err := e.Run(planted, "sessions", "scrub", string(id), "--yes")
			if err == nil {
				t.Fatalf("scrub finished, so the daemon didn't crash at %s: %s", point, out)
			}
			daemon.Wait(t)
			if strings.Contains(out, planted) {
				t.Errorf("the CLI printed the secret: %q", out)
			}

			after := e.CheckLog(id)
			if len(after) != len(before) {
				t.Fatalf("%d entries before, %d after the crash", len(before), len(after))
			}
			for i := range after {
				if after[i].Seq != before[i].Seq || after[i].Item.ID != before[i].Item.ID {
					t.Errorf("entry %d moved: %d/%s, was %d/%s", i, after[i].Seq, after[i].Item.ID, before[i].Seq, before[i].Item.ID)
				}
			}

			e.Serve()
			if out, err := e.Run(planted, "sessions", "scrub", string(id), "--yes"); err != nil {
				t.Fatalf("scrub again: %v\n%s", err, out)
			}
			dir := filepath.Join(e.Home, "sessions", string(id))
			if left := holding(t, dir); len(left) > 0 {
				t.Errorf("still holding it: %v", left)
			}
			final := e.CheckLog(id)
			stones := Of(final, event.KindTombstone)
			if len(final) != len(before) || len(stones) != 2 {
				t.Errorf("%d entries, %d tombstones", len(final), len(stones))
			}
			if s := e.Session(id); s.LastSeq != uint64(len(before)) {
				t.Errorf("the daemon reads %d entries", s.LastSeq)
			}
		})
	}
}

// oldTree makes a parent and a child last touched long ago, with a blob the child
// put, also long ago.
// keepSessions turns off the daemon's own removal of old sessions, so that a test
// decides when gc runs.
func (e *Env) keepSessions() {
	e.t.Helper()
	f, err := os.OpenFile(filepath.Join(e.Home, "omni.conf"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		e.t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString("\n[sessions]\nretention_days = 0\n"); err != nil {
		e.t.Fatal(err)
	}
}

func (e *Env) oldTree(parent, child event.SessionID) {
	e.t.Helper()
	root := filepath.Join(e.Home, "sessions")
	store := sessionlog.NewStore(root)
	ctx := context.Background()
	long := time.Now().Add(-90 * 24 * time.Hour)
	for _, m := range []event.SessionMeta{
		{ID: parent, Kind: "native", CreatedAtMs: long.UnixMilli()},
		{ID: child, Kind: "native", CreatedAtMs: long.UnixMilli(), Parent: &event.ParentRef{Session: parent}},
	} {
		l, lease, err := store.Create(ctx, m)
		if err != nil {
			e.t.Fatal(err)
		}
		l.Close()
		lease.Release()
	}
	blobs := filepath.Join(e.Home, "blobs")
	if _, err := sessionlog.NewBlobs(blobs, root).Put(child, strings.NewReader("old content")); err != nil {
		e.t.Fatal(err)
	}
	filepath.WalkDir(blobs, func(p string, _ fs.DirEntry, _ error) error {
		os.Chtimes(p, long, long)
		return nil
	})
}

func blobFiles(t *testing.T, home string) int {
	t.Helper()
	n := 0
	filepath.WalkDir(filepath.Join(home, "blobs", "sha256"), func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return nil
	})
	return n
}

// A daemon killed at any step of a gc leaves sessions that list and logs that read,
// and the next gc finishes what it started. A session in use meanwhile is never
// touched.
func TestGCSurvivesADaemonKilledAtEveryStep(t *testing.T) {
	for _, point := range []string{"delete.unlisted", "gc.deleted", "blobs.removed"} {
		t.Run(point, func(t *testing.T) {
			e := New(t)
			// The daemon would remove the old tree on its own as it starts, under this
			// test's checks: here only the gc the test runs removes anything.
			e.keepSessions()
			e.oldTree("ses_parent", "ses_child")
			e.leakySession("ses_recent")
			recentBlob, err := sessionlog.NewBlobs(filepath.Join(e.Home, "blobs"), filepath.Join(e.Home, "sessions")).Put("ses_recent", strings.NewReader("new content"))
			if err != nil {
				t.Fatal(err)
			}

			daemon := e.ServeWith(crashAt + "=" + point)
			out, err := e.Run("", "sessions", "gc", "--older-than", "30", "--yes")
			if err == nil {
				t.Fatalf("gc finished, so the daemon didn't crash at %s: %s", point, out)
			}
			daemon.Wait(t)

			e.Serve()
			for _, s := range e.Sessions() {
				e.CheckLog(s.ID)
			}
			e.CheckLog("ses_recent")

			out, err = e.Run("", "sessions", "gc", "--older-than", "30", "--yes")
			if err != nil {
				t.Fatalf("gc again: %v\n%s", err, out)
			}
			if point == "delete.unlisted" {
				// The child's delete was cut short just now, and what it left is no session
				// but is as young as the crash. It goes once it too is past retention.
				child := filepath.Join(e.Home, "sessions", "ses_child")
				if _, err := os.Stat(child); err != nil {
					t.Fatalf("the young leftover went at once: %v", err)
				}
				long := time.Now().Add(-90 * 24 * time.Hour)
				filepath.WalkDir(child, func(p string, _ fs.DirEntry, _ error) error {
					os.Chtimes(p, long, long)
					return nil
				})
				if out, err := e.Run("", "sessions", "gc", "--older-than", "30", "--yes"); err != nil {
					t.Fatalf("gc once it's old: %v\n%s", err, out)
				}
			}
			for _, id := range []string{"ses_parent", "ses_child"} {
				if _, err := os.Stat(filepath.Join(e.Home, "sessions", id)); !os.IsNotExist(err) {
					t.Errorf("%s is still there: %v", id, err)
				}
			}
			if n := blobFiles(t, e.Home); n != 1 {
				t.Errorf("%d blobs, want the recent session's one", n)
			}
			got := e.Sessions()
			if len(got) != 1 || got[0].ID != "ses_recent" {
				t.Errorf("sessions %+v", got)
			}
			r, err := sessionlog.NewBlobs(filepath.Join(e.Home, "blobs"), filepath.Join(e.Home, "sessions")).Get("ses_recent", recentBlob)
			if err != nil {
				t.Errorf("the recent session's blob: %v", err)
			} else {
				r.Close()
			}
			var resolved api.SessionResult
			c := e.Dial()
			ctx, cancel := context.WithTimeout(context.Background(), Wait)
			defer cancel()
			if err := c.Call(ctx, "session.resolve", api.ResolveAddressParams{Address: "ses_parent"}, &resolved); err == nil {
				t.Errorf("the removed parent still resolves: %+v", resolved.Session)
			}
		})
	}
}
