package daemon

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// gc removes captures past their retention as well as sessions past theirs, and says
// how many: a week by default, while the session itself stays for a month.
func TestGCRemovesCapturesPastTheirRetention(t *testing.T) {
	d := newRetentionDaemon(t)
	id := event.SessionID("ses_browsed")
	d.session(t, event.SessionMeta{ID: id, Kind: "native"}, false, ended())
	dir := filepath.Join(d.root, string(id))
	if _, err := (&tools.CaptureStore{Root: d.root, Session: id}).Keep([]byte(`"a page"`)); err != nil {
		t.Fatal(err)
	}
	if _, err := sessionlog.OpenRequests(dir).PutRequest("main", []byte(`{"page":"a page"}`)); err != nil {
		t.Fatal(err)
	}

	d.clock.Store(time.Now().Add(6 * 24 * time.Hour).UnixMilli())
	if got := nativeCall[api.GCResult](t, d.c, "sessions.gc", api.GCParams{}); got.Captures != 0 || len(got.Removed) != 0 {
		t.Fatalf("%+v", got)
	}
	d.clock.Store(time.Now().Add(8 * 24 * time.Hour).UnixMilli())
	got := nativeCall[api.GCResult](t, d.c, "sessions.gc", api.GCParams{})
	if got.Captures != 1 || got.CaptureRequests != 1 || len(got.Removed) != 0 {
		t.Fatalf("%+v", got)
	}
	if d.gone(id) {
		t.Fatal("the session went with its captures")
	}
	if _, err := os.Stat(filepath.Join(dir, "requests")); !os.IsNotExist(err) {
		t.Fatalf("the stored requests stayed: %v", err)
	}
}

func TestCaptureRetentionComesFromTheConfig(t *testing.T) {
	home := t.TempDir()
	m := Models{Home: home}
	if got := m.CaptureRetention(); got != 7*24*time.Hour {
		t.Fatalf("default %v", got)
	}
}
