package daemon

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/address"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

// The session sweep: the daemon deletes sessions nothing has touched for
// sessions.retention_days on its own, 90 by default, by session.gc's rules. The
// clock is the daemon's own, moved on; nothing waits for days to pass.

const day = 24 * time.Hour

// later moves the daemon's clock to this many days from now.
func (d retentionDaemon) later(days int) {
	d.clock.Store(time.Now().Add(time.Duration(days) * day).UnixMilli())
}

func (d retentionDaemon) sweep(t *testing.T) api.GCResult {
	t.Helper()
	got, err := d.srv.SweepSessions(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func nativeMeta(id event.SessionID) event.SessionMeta {
	return event.SessionMeta{ID: id, Kind: "native"}
}

func childMeta(id, parent event.SessionID) event.SessionMeta {
	return event.SessionMeta{ID: id, Kind: "native", Parent: &event.ParentRef{Session: parent, ToolCallID: "tc"}}
}

func asking() event.Item {
	return event.Item{ID: "itm_ask", Body: event.ApprovalRequest{ApprovalID: "apr_1", Subject: event.Subject{Type: "tool", Tool: "bash"},
		Title: "run it", Options: []event.ApprovalOption{event.AllowOnce, event.RejectOnce}}}
}

func TestTheDaemonDeletesSessionsUntouchedForNinetyDaysByDefault(t *testing.T) {
	d := newRetentionDaemonKeeping(t, nil)
	d.session(t, nativeMeta("ses_old"), false, ended())
	d.session(t, childMeta("ses_old_child", "ses_old"), false, ended())

	d.later(89)
	if got := d.sweep(t); len(got.Removed) != 0 || len(got.Skipped) != 0 {
		t.Fatalf("at 89 days: %+v", got)
	}
	if d.gone("ses_old") {
		t.Fatal("removed before its time")
	}

	d.later(91)
	d.fresh(t, "ses_new")
	got := d.sweep(t)
	if !slices.Equal(got.Removed, []event.SessionID{"ses_old"}) {
		t.Fatalf("at 91 days: %+v", got)
	}
	for _, id := range []event.SessionID{"ses_old", "ses_old_child"} {
		if !d.gone(id) {
			t.Errorf("%s is still there", id)
		}
	}
	// Removed as session.gc removes: its address answers "gone", not "never was".
	names := NewNames(d.home, d.store)
	if _, err := names.Resolve(ctx(t), "ses_old"); !errors.Is(err, address.ErrGone) {
		t.Errorf("its address: %v", err)
	}
}

func TestNoRetentionMeansNothingIsDeletedOnItsOwn(t *testing.T) {
	d := newRetentionDaemonKeeping(t, func() time.Duration { return 0 })
	d.session(t, nativeMeta("ses_old"), false, ended())

	d.later(3650)
	if got := d.sweep(t); len(got.Removed) != 0 {
		t.Fatalf("%+v", got)
	}
	if d.gone("ses_old") {
		t.Fatal("removed with retention off")
	}
	// A person running gc says how old, as the setting doesn't.
	if code := refusal(t, d.c, "session.gc", api.GCParams{}); code != api.CodeInvalidParams {
		t.Errorf("gc with no age: %s", code)
	}
	got := nativeCall[api.GCResult](t, d.c, "session.gc", api.GCParams{OlderThanDays: 30})
	if !slices.Equal(got.Removed, []event.SessionID{"ses_old"}) {
		t.Errorf("gc with an age: %+v", got)
	}
}

// A clock that jumps forward makes every session look old at once. The daemon's own
// sweep then keeps them, and says why, until something newer than the cutoff happens.
func TestTheDaemonKeepsHistoryWhenTheClockJumpsForward(t *testing.T) {
	d := newRetentionDaemonKeeping(t, nil)
	d.session(t, nativeMeta("ses_old"), false, ended())

	d.later(400)
	got, err := d.srv.SweepSessions(ctx(t))
	if !errors.Is(err, api.ErrClockSuspect) || len(got.Removed) != 0 {
		t.Fatalf("sweep after the jump: %+v, %v", got, err)
	}
	if d.gone("ses_old") {
		t.Fatal("removed on a clock that may be wrong")
	}
	var mu sync.Mutex
	var said []string
	run, stop := context.WithCancel(ctx(t))
	defer stop()
	go d.srv.SweepSessionsEvery(run, func(f string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		said = append(said, fmt.Sprintf(f, a...))
	})
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(said) > 0
	})
	stop()
	mu.Lock()
	defer mu.Unlock()
	if len(said) != 1 || !strings.Contains(said[0], "not removing old sessions") {
		t.Errorf("said %q", said)
	}

	// A person asking is another matter, and so is new activity.
	d.fresh(t, "ses_new")
	if got := d.sweep(t); !slices.Equal(got.Removed, []event.SessionID{"ses_old"}) {
		t.Errorf("after new activity: %+v", got)
	}
}

// What runs, what a client follows, and a tree with a session that hasn't finished
// all stay, however old, and are said to. Once let go, the first two go at the next
// sweep.
func TestTheDaemonLeavesHeldFollowedAndUnfinishedTrees(t *testing.T) {
	d := newRetentionDaemonKeeping(t, nil)
	d.session(t, nativeMeta("ses_free"), false, ended())
	lease := d.session(t, nativeMeta("ses_running"), true, ended())
	d.session(t, nativeMeta("ses_followed"), false, ended())
	d.session(t, nativeMeta("ses_parent"), false, ended())
	d.session(t, childMeta("ses_asking", "ses_parent"), false, asking())

	follower := d.dial(t, "phone")
	nativeCall[api.SubscribeResult](t, follower, "session.subscribe", api.SubscribeParams{SessionID: "ses_followed"})

	d.later(91)
	d.fresh(t, "ses_new")
	got := d.sweep(t)
	if !slices.Equal(got.Removed, []event.SessionID{"ses_free"}) {
		t.Fatalf("removed %v", got.Removed)
	}
	reasons := map[event.SessionID]string{}
	for _, s := range got.Skipped {
		reasons[s.SessionID] = s.Reason
	}
	if reasons["ses_running"] != "in use" || reasons["ses_followed"] != "in use" ||
		!strings.Contains(reasons["ses_parent"], "waiting for an answer") || len(reasons) != 3 {
		t.Errorf("skipped %+v", got.Skipped)
	}
	for _, id := range []event.SessionID{"ses_running", "ses_followed", "ses_parent", "ses_asking"} {
		if d.gone(id) {
			t.Errorf("%s was removed", id)
		}
	}

	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	follower.Close()
	waitFor(t, func() bool {
		got = d.sweep(t)
		return d.gone("ses_followed")
	})
	if !d.gone("ses_running") || d.gone("ses_parent") || d.gone("ses_asking") {
		t.Errorf("after letting go: %+v", got)
	}
}

// The daemon sweeps as soon as it starts, not an hour in.
func TestTheDaemonSweepsOnStart(t *testing.T) {
	d := newRetentionDaemonKeeping(t, nil)
	d.session(t, nativeMeta("ses_old"), false, ended())
	d.later(91)
	d.fresh(t, "ses_new")
	run, stop := context.WithCancel(ctx(t))
	defer stop()
	go d.srv.SweepSessionsEvery(run, t.Logf)
	waitFor(t, func() bool { return d.gone("ses_old") })
}

func (d retentionDaemon) dial(t *testing.T, name string) *api.Client {
	t.Helper()
	c, _, err := api.Dial(ctx(t), filepath.Join(d.home, "s.sock"), api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: name, ID: name}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}
