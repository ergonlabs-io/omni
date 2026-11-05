package daemon

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// A command's connection to github.com puts a taint mark on the session's log, and the
// proxy's next read of the taint sees it.
func TestEgressMarkReachesTheTaintTheProxyReads(t *testing.T) {
	ctx := context.Background()
	store := sessionlog.NewStore(filepath.Join(t.TempDir(), "sessions"))
	log, lease, err := store.Create(ctx, event.SessionMeta{ID: "ses_egress", Kind: "native"})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	defer log.Close()
	tainted := taintOf(log)
	if got, err := tainted(ctx); err != nil || got {
		t.Fatalf("a new session: tainted %v, %v", got, err)
	}
	if err := markTaint(api.NativeSession{Log: log, Lease: lease})(ctx, "github.com"); err != nil {
		t.Fatal(err)
	}
	if got, err := tainted(ctx); err != nil || !got {
		t.Fatalf("after the mark: tainted %v, %v", got, err)
	}
	entries, err := log.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, e := range entries {
		if tt, ok := e.Item.Body.(event.Taint); ok && tt.Source == "bash:egress:github.com" && tt.By == event.TaintPeer {
			found = true
		}
	}
	if !found {
		t.Error("no github.com mark on the log")
	}
}
