package api

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// sessionFixtures are the sessions sessionlog checks in, of each format this daemon
// meets: one as this release writes it, one from before the format was named, one
// with fields this build doesn't know, and one a newer omni wrote.
const sessionFixtures = "../../sessionlog/testdata/formats"

func (h *harness) copySessions(t *testing.T) {
	t.Helper()
	root := filepath.Join(h.home, "sessions")
	err := filepath.WalkDir(sessionFixtures, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(sessionFixtures, path)
		dst := filepath.Join(root, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o700)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCheckedInSessionsAreServed(t *testing.T) {
	h := unstartedHarness(t, nil)
	h.copySessions(t)
	h.start()
	c := h.client("formats")

	listed := map[event.SessionID]bool{}
	for _, s := range rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{}).Sessions {
		listed[s.ID] = true
	}
	for _, id := range []event.SessionID{"v1-s1", "unnamed-s2", "extra-s3"} {
		t.Run(string(id), func(t *testing.T) {
			if !listed[id] {
				t.Errorf("not listed: %v", listed)
			}
			read := rpc[ReadResult](t, c, "session.read", ReadParams{SessionID: id, From: 1})
			if len(read.Entries) < 5 {
				t.Fatalf("read %d entries", len(read.Entries))
			}
			bad := read.Entries[3].Item
			if u, ok := bad.Body.(event.Unknown); !ok || u.Type != event.KindNotice || u.Malformed == "" {
				t.Errorf("the bad notice came back as %#v", bad)
			}
			if n, ok := read.Entries[4].Item.Body.(event.Notice); !ok || n.Text != "after the bad one" {
				t.Errorf("seq 5 came back as %#v", read.Entries[4].Item)
			}

			zero := uint64(0)
			sub := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: id, From: &zero})
			for i := range read.Entries {
				e := nextEntry(t, c)
				if e.Seq != read.Entries[i].Seq || e.Item.ID != read.Entries[i].Item.ID {
					t.Fatalf("subscription gave seq %d %s, want %d %s", e.Seq, e.Item.ID, read.Entries[i].Seq, read.Entries[i].Item.ID)
				}
			}
			rpc[struct{}](t, c, "session.unsubscribe", UnsubscribeParams{SubscriptionID: sub.SubscriptionID})
		})
	}

	// What walks every session goes past it.
	if _, err := h.srv.launches(context.Background()); err != nil {
		t.Errorf("launches: %v", err)
	}
	if listed["newer-s4"] {
		t.Error("listed the session a newer omni wrote")
	}
	for _, method := range []string{"session.read", "session.subscribe"} {
		var params any = ReadParams{SessionID: "newer-s4", From: 1}
		if method == "session.subscribe" {
			params = SubscribeParams{SessionID: "newer-s4"}
		}
		e := refused(t, c, method, params, CodeNewerFormat)
		if !strings.Contains(e.Message, "newer omni") || !strings.Contains(e.Message, "update omni") || strings.Contains(e.Message, h.home) {
			t.Errorf("%s: %q", method, e.Message)
		}
	}
}
