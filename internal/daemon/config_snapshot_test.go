package daemon

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// A snapshot reads config once, and answers from that read however config changes
// after; the Models it came from goes on reading config as it is.
func TestASnapshotReadsConfigOnce(t *testing.T) {
	m := modelsIn(t, "[native]\nmodel = \"first\"\n")
	snap := m.Snapshot()
	if got := snap.Default(); got != "first" {
		t.Fatalf("default %q", got)
	}
	if err := os.WriteFile(config.GlobalConfigPath(m.Home), []byte("[native]\nmodel = \"second\"\n[sandbox]\nexternal = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := snap.Default(); got != "first" {
		t.Errorf("the snapshot's default went to %q", got)
	}
	if snap.SandboxExternal() {
		t.Error("the snapshot saw a change made after its read")
	}
	if got := m.Default(); got != "second" || !m.SandboxExternal() {
		t.Errorf("the daemon's default is %q, external %v", got, m.SandboxExternal())
	}
	if got := m.Snapshot().Default(); got != "second" {
		t.Errorf("a new snapshot's default is %q", got)
	}
}

// Prepare, Settle and Run each start from one runConfig, the daemon's snapshot,
// and ask nothing of config any other way.
func TestARunStartsFromOneSnapshot(t *testing.T) {
	ctx := context.Background()
	store := sessionlog.NewStore(t.TempDir())
	log, lease, err := store.Create(ctx, event.SessionMeta{ID: "ses_s", Kind: "native", CreatedAtMs: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	defer lease.Release()
	s := api.NativeSession{Meta: event.SessionMeta{ID: "ses_s", ProjectID: "prj_p"}, Log: log, Lease: lease}

	asked := func(string) { t.Error("a field of Native was asked, not the snapshot") }
	n := &Native{
		Root:         t.TempDir(),
		DefaultModel: func() string { asked("DefaultModel"); return "" },
		ProjectModel: func(event.ProjectID) (string, bool) { asked("ProjectModel"); return "", false },
		Provider: func(event.SessionMeta) (provider.Provider, Reach, error) {
			asked("Provider")
			return nil, Reach{}, errors.New("field")
		},
	}
	snapshots, models := 0, map[string]int{}
	n.snapshot = func() runConfig {
		snapshots++
		return runConfig{
			DefaultModel: func() string { models["default"]++; return "m" },
			Provider: func(event.SessionMeta) (provider.Provider, Reach, error) {
				models["provider"]++
				return nil, Reach{}, errors.New("no API")
			},
		}
	}
	if err := n.Prepare(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := n.Settle(ctx, s); err == nil {
		t.Fatal("settled with no API")
	}
	if err := n.Run(ctx, s); err == nil {
		t.Fatal("ran with no API")
	}
	if snapshots != 3 || models["default"] != 3 || models["provider"] != 3 {
		t.Errorf("%d snapshots, asked %v", snapshots, models)
	}
}
