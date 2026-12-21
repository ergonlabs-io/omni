package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/ergonlabs-io/omni/internal/checkpoint"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// checkpointsDir is a session's store, under its directory in omni's home. That's on
// the sandbox's floor, so no command and no tool can read it or change its history.
const checkpointsDir = "checkpoints"

var _ api.Reverter = (*Native)(nil)

// openCheckpoints opens a session's store. It asks the sandbox what's kept from the
// session, if it knows, which what stands in for one in a test may not.
func (n *Native) openCheckpoints(meta event.SessionMeta, sb tools.Sandbox) (*checkpoint.Store, error) {
	dir, err := sessionlog.Dir(n.Root, meta.ID)
	if err != nil {
		return nil, err
	}
	workspace, err := loop.Workspace(meta)
	if err != nil {
		return nil, err
	}
	workspace, err = project.Canonical(workspace)
	if err != nil {
		return nil, err
	}
	opts := checkpoint.Options{Dir: filepath.Join(dir, checkpointsDir), Root: workspace, Trash: n.Trash}
	if differ, ok := n.Documents.(interface {
		Diff(context.Context, string, []byte, []byte, int) (string, int, int, int, error)
	}); ok {
		opts.DocumentDiff = differ.Diff
	}
	// Every session's store says where its documents came from, so that a turn's diff
	// of the person's own files doesn't taint: see docs.TurnChanges.
	opts.Downloaded = docs.DownloadedFile
	if n.Retention != nil {
		opts.Retention.MaxAge = n.Retention()
	}
	if held, ok := sb.(interface{ Held() ([]string, error) }); ok {
		opts.Held = held.Held
	}
	return checkpoint.Open(opts)
}

// keepCheckpoints is the store of a run, which is when old states go.
func (n *Native) keepCheckpoints(ctx context.Context, s api.NativeSession, sb tools.Sandbox) (*checkpoint.Store, error) {
	store, err := n.openCheckpoints(s.Meta, sb)
	if err != nil {
		return nil, err
	}
	if err := store.Prune(ctx); err != nil {
		return nil, err
	}
	return store, nil
}

// sweepCheckpoints removes the stores of sessions that aren't running to prune their
// own. It goes by when each last changed, so a session used today keeps its store.
// retention is sessions.retention_days, the same number Prune and session.gc use.
func sweepCheckpoints(ctx context.Context, root string, retention time.Duration) error {
	_, err := checkpoint.Sweep(ctx, root, checkpointsDir, time.Now().Add(-retention))
	return err
}

var _ api.CheckpointStores = (*Native)(nil)

// RemoveCheckpoints implements api.CheckpointStores. Nothing can be adding to the
// store: the caller holds the session.
func (n *Native) RemoveCheckpoints(meta event.SessionMeta) (bool, error) {
	dir, err := sessionlog.Dir(n.Root, meta.ID)
	if err != nil {
		return false, err
	}
	store := filepath.Join(dir, checkpointsDir)
	if _, err := os.Lstat(store); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return true, checkpoint.Remove(store)
}

// SweepCheckpoints implements api.CheckpointStores.
func (n *Native) SweepCheckpoints(ctx context.Context, cutoff time.Time) (int, error) {
	return checkpoint.Sweep(ctx, n.Root, checkpointsDir, cutoff)
}

// Checkpoints implements api.Reverter. Nothing is walked, so it takes no sandbox.
func (n *Native) Checkpoints(ctx context.Context, meta event.SessionMeta) ([]checkpoint.Record, error) {
	store, err := n.openCheckpoints(meta, nil)
	if err != nil {
		return nil, err
	}
	return store.List(ctx)
}

// Revert implements api.Reverter. It runs in the daemon, where nothing confines it,
// so it asks the session's own sandbox before it writes anything: a revert can't do
// what the session couldn't.
func (n *Native) Revert(ctx context.Context, s api.NativeSession, o checkpoint.RevertOptions) (checkpoint.Outcome, error) {
	defer n.holdScratch(s.Meta.ID)()
	sb, err := n.confine(s)
	if err != nil {
		return checkpoint.Outcome{}, err
	}
	defer sb.Close()
	store, err := n.openCheckpoints(s.Meta, sb)
	if err != nil {
		return checkpoint.Outcome{}, err
	}
	o.Check = sb.CheckWrite
	return store.Revert(ctx, o)
}

// turnChanges is a store's turn review in the document service's terms.
func turnChanges(store *checkpoint.Store) func(context.Context, event.TurnID) (docs.TurnChanges, error) {
	ends := func(origins []checkpoint.DocOrigin) []docs.DocEnd {
		out := make([]docs.DocEnd, len(origins))
		for i, o := range origins {
			out[i] = docs.DocEnd{Path: o.Path, Changed: time.Unix(0, o.ChangedNs), Downloaded: o.Downloaded}
		}
		return out
	}
	return func(ctx context.Context, turn event.TurnID) (docs.TurnChanges, error) {
		r, err := store.TurnReview(ctx, turn)
		return docs.TurnChanges{
			Changes: r.Changes, Before: ends(r.Before), After: ends(r.After), Known: r.Known,
			BeforeMarked: r.BeforeMarked, AfterMarked: r.AfterMarked, MarkedKnown: r.MarkedKnown,
		}, err
	}
}
