package api

import (
	"context"
	"errors"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// listThenStop is a daemon told to go down just as the GC has listed its sessions.
type listThenStop struct {
	sessionlog.Store
	stop context.CancelFunc
}

func (l *listThenStop) List(ctx context.Context, f event.SessionFilter) ([]event.SessionMeta, error) {
	all, err := l.Store.List(ctx, f)
	if l.stop != nil {
		l.stop()
	}
	return all, err
}

// The session GC stops between trees once the daemon going down cancels it, and
// says so, rather than going through every session first.
func TestTheSessionGCStopsWithItsContext(t *testing.T) {
	h := unstartedHarness(t, nil)
	store := &listThenStop{Store: h.store}
	h.store = store
	h.tune = func(s *Server) { s.cfg.Names = someNames{} }
	h.start()
	newSession(t, h, "ses_a")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store.stop = cancel
	c := &call{ctx: ctx, s: h.srv, method: "sessions.gc"}
	if _, err := c.sessionsGC(GCParams{DryRun: true}); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}
