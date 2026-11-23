package api

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// unreadable fails drive's read of one session's meta, once gone names it, and no
// other read: so a run that ended with work for another finds it, and then can't
// start that one.
type unreadable struct {
	sessionlog.Store
	gone atomic.Value // the event.SessionID drive can't read
}

func (u *unreadable) Get(ctx context.Context, id event.SessionID) (event.SessionMeta, error) {
	if u.gone.Load() == id && calledByDrive() {
		return event.SessionMeta{}, errors.New("unreadable")
	}
	return u.Store.Get(ctx, id)
}

// calledByDrive says whether drive itself, and not something it called, asked for
// the meta through nativeWriter.
func calledByDrive() bool {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for f, more := frames.Next(); more; f, more = frames.Next() {
		if strings.HasSuffix(f.Function, ".(*Server).nativeWriter") {
			next, _ := frames.Next()
			return strings.HasSuffix(next.Function, ".(*Server).drive")
		}
	}
	return false
}

// A run that has more to do but can't start again still ends: what waits on the
// run's end hears of it, here the firing that started it.
func TestARunThatCantGoAgainStillEnds(t *testing.T) {
	h := unstartedHarness(t, newFakeNative())
	store := &unreadable{Store: h.store}
	h.store = store
	h.start()
	c := h.client("a")
	s, f := h.nativeSession(c)
	h.srv.sched.mu.Lock()
	fired := &firing{id: "sch_x", session: s.ID}
	h.srv.sched.firings[s.ID] = fired
	h.srv.sched.mu.Unlock()

	say(t, c, s.ID, "m1", "one")
	started(t, f)
	// Input while it runs is work for another run, and that one can't start.
	say(t, c, s.ID, "m2", "two")
	store.gone.Store(s.ID)
	f.finish <- nil
	waitFor(t, func() bool {
		h.srv.sched.mu.Lock()
		defer h.srv.sched.mu.Unlock()
		return fired.stopped
	})
	if n := f.runCount(); n != 1 {
		t.Errorf("%d runs", n)
	}
}
