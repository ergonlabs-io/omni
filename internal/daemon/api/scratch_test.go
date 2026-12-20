package api

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// scratchNative keeps scratch folders, and records which it was told to remove.
type scratchNative struct {
	*fakeNative
	mu      sync.Mutex
	removed []event.SessionID
}

func (n *scratchNative) RemoveScratch(id event.SessionID) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.removed = append(n.removed, id)
	return nil
}

func (n *scratchNative) SweepScratch(context.Context, func(event.SessionID) bool) (int, error) {
	return 0, nil
}

// Deleting a session takes its scratch folder with it.
func TestDeletingASessionRemovesItsScratchFolder(t *testing.T) {
	n := &scratchNative{fakeNative: newFakeNative()}
	_, person, s := agentAndPerson(t, n, func(s *Server) { s.cfg.Names = buryingNames{} })
	rpc[Empty](t, person, "session.delete", SessionRef{SessionID: s.ID})
	n.mu.Lock()
	defer n.mu.Unlock()
	if !slices.Equal(n.removed, []event.SessionID{s.ID}) {
		t.Errorf("removed %v", n.removed)
	}
}
