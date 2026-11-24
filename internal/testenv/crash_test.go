//go:build unix

package testenv

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

func TestMain(m *testing.M) { os.Exit(Main(m)) }

// grant writes to a session through the daemon, which hands the item to whatever
// writes the session. A wrapped session refuses a person's message, so this is the
// item that stands in for anything the daemon originates.
func grant(t *testing.T, c *api.Client, id event.SessionID, path, key string) uint64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), Wait)
	defer cancel()
	var r api.SeqResult
	err := c.Call(ctx, "session.grantFolder", api.GrantFolderParams{SessionID: id, ClientMsgID: key, Path: path, Access: event.AccessRO}, &r)
	if err != nil {
		t.Fatalf("grant through the writer: %v", err)
	}
	return r.Seq
}

func subscribe(t *testing.T, c *api.Client, id event.SessionID, from uint64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), Wait)
	defer cancel()
	if err := c.Call(ctx, "session.subscribe", api.SubscribeParams{SessionID: id, From: &from}, nil); err != nil {
		t.Fatal(err)
	}
}

// nextEntry waits for the next entry of a kind on a subscription.
func nextEntry(t *testing.T, c *api.Client, kind event.Kind) event.Entry {
	t.Helper()
	timeout := time.After(Wait)
	for {
		select {
		case n, ok := <-c.Notifications():
			if !ok {
				t.Fatal("connection closed")
			}
			if n.Method != api.NotifyEntry {
				continue
			}
			var p api.EntryParams
			if err := json.Unmarshal(n.Params, &p); err != nil {
				t.Fatal(err)
			}
			if p.Entry.Item.Body.ItemKind() == kind {
				return p.Entry
			}
		case <-timeout:
			t.Fatalf("no %s entry", kind)
		}
	}
}

// The daemon dies with a model call in flight. The agent doesn't notice: the call
// finishes and the next ones go through and are logged. The next daemon re-adopts
// the session from its socket, reads it through its writer and writes to it
// through its writer, and the log has everything once.
func TestDaemonKilledMidSession(t *testing.T) {
	e := New(t)
	a := e.Launch()
	e.WaitFor("the daemon the launch started", func() bool { return e.DaemonPID() > 0 })
	launchPID := a.Launch.Cmd.Process.Pid
	a.Call()

	release := e.HoldModel()
	a.StartCall()
	e.WaitFor("a model call in flight", func() bool { return e.Calls.Load() == 2 })
	e.KillDaemon()
	release()
	a.Call() // the one in flight returns, and this one still gets through
	a.Call()
	if !a.Running() {
		t.Fatal("the agent stopped with the daemon")
	}
	if !Alive(launchPID) {
		t.Fatalf("the launch process stopped with the daemon: %q", a.Launch.Output())
	}

	// A call's items are written after the agent has its answer, by the recorder's
	// own goroutines, so the log is only whole once each of the four calls has its
	// final item in it.
	e.WaitFor("every call to be logged", func() bool { return e.finishedCalls(a.ID) == 4 })

	e.Serve()
	s := e.WaitForState(a.ID, api.StateIdle)
	head := e.Head(a.ID)
	e.WaitFor("the daemon to read the whole log", func() bool { return e.Session(a.ID).LastSeq == head })
	if s.Kind != "wrapped:claude" {
		t.Errorf("kind %q", s.Kind)
	}

	// The daemon reaches the session through its launch process, both ways.
	c := e.Dial()
	subscribe(t, c, a.ID, head+1)
	seq := grant(t, c, a.ID, filepath.Dir(e.Home), "after-restart")
	if seq != head+1 {
		t.Errorf("grant at seq %d, want %d", seq, head+1)
	}
	if got := nextEntry(t, c, event.KindFolderGrant); got.Seq != seq {
		t.Errorf("subscription saw the grant at %d", got.Seq)
	}
	a.Call()
	if got := nextEntry(t, c, event.KindModelCall); got.Seq <= seq {
		t.Errorf("subscription saw a model call at %d", got.Seq)
	}
	if again := grant(t, c, a.ID, filepath.Dir(e.Home), "after-restart"); again != seq {
		t.Errorf("a retried grant landed again, at %d", again)
	}

	a.Stop()
	entries := e.CheckLog(a.ID)
	if got := len(Of(entries, event.KindModelCall)); got != 5 || e.Calls.Load() != 5 {
		t.Errorf("%d model calls logged, %d reached the model, want 5", got, e.Calls.Load())
	}
	if got := len(Of(entries, event.KindFolderGrant)); got != 1 {
		t.Errorf("%d grants", got)
	}
	if slices.Contains(Notices(entries), api.NoticeEnded) {
		t.Error("a session whose launch process exited cleanly was marked as killed")
	}
	// One writer the whole time: nothing moved the lease.
	for _, entry := range entries {
		if entry.Epoch != entries[0].Epoch {
			t.Fatalf("seq %d at epoch %d, after %d", entry.Seq, entry.Epoch, entries[0].Epoch)
		}
	}
}

// The launch process dies with a model call in flight. The log is whole, the
// daemon marks the session ended, once, and a later daemon leaves that alone.
func TestLaunchKilledMidSession(t *testing.T) {
	e := New(t)
	a := e.Launch()
	e.WaitFor("the daemon the launch started", func() bool { return e.DaemonPID() > 0 })
	a.Call()
	a.Call()
	// A model call's items reach the log a moment after it returns, batched with
	// the fsync of its request body, and a kill in that moment loses them. That is
	// the recorder's choice, and what this checks is everything before it.
	e.WaitFor("both calls to be logged", func() bool { return e.ModelCalls(a.ID) >= 2 })

	release := e.HoldModel()
	a.StartCall()
	e.WaitFor("a model call in flight", func() bool { return e.Calls.Load() == 3 })
	a.KillLaunch()
	release()

	ended := e.WaitForState(a.ID, api.StateEnded)
	entries := e.CheckLog(a.ID)
	checkEndedOnce(t, entries)
	if ended.LastSeq != uint64(len(entries)) {
		t.Errorf("the daemon shows seq %d of %d", ended.LastSeq, len(entries))
	}
	if got := len(Of(entries, event.KindModelCall)); got != 2 && got != 3 {
		t.Errorf("%d model calls logged, want the two that finished and maybe the one in flight", got)
	}

	// Another daemon finds nothing more to do.
	e.KillDaemon()
	e.Serve()
	if got := e.WaitForState(a.ID, api.StateEnded); got.LastSeq != ended.LastSeq {
		t.Errorf("seq %d after a restart, was %d", got.LastSeq, ended.LastSeq)
	}
	if again := e.CheckLog(a.ID); len(again) != len(entries) {
		t.Errorf("%d entries after a restart, was %d", len(again), len(entries))
	}
}

// Both die, the launch process while no daemon runs. The daemon that comes up next
// is the one that finds the session's writer gone. A second session that is still
// running is re-adopted beside it, and is not ended.
func TestLaunchKilledWhileTheDaemonIsDown(t *testing.T) {
	e := New(t)
	dead := e.Launch()
	e.WaitFor("the daemon the launch started", func() bool { return e.DaemonPID() > 0 })
	alive := e.Launch()
	dead.Call()
	alive.Call()

	e.KillDaemon()
	dead.KillLaunch()
	alive.Call()

	e.Serve()
	e.WaitForState(dead.ID, api.StateEnded)
	e.WaitForState(alive.ID, api.StateIdle)
	checkEndedOnce(t, e.CheckLog(dead.ID))

	alive.Call()
	alive.Stop()
	entries := e.CheckLog(alive.ID)
	if got := len(Of(entries, event.KindModelCall)); got != 3 {
		t.Errorf("%d model calls logged in the live session", got)
	}
	if slices.Contains(Notices(entries), api.NoticeEnded) {
		t.Error("the session that kept running was marked ended")
	}
}

func checkEndedOnce(t *testing.T, entries []event.Entry) {
	t.Helper()
	notices := Notices(entries)
	if n := len(slices.DeleteFunc(slices.Clone(notices), func(c string) bool { return c != api.NoticeEnded })); n != 1 {
		t.Fatalf("%d %s notices: %q", n, api.NoticeEnded, notices)
	}
	if last := entries[len(entries)-1].Item.Body; last.ItemKind() != event.KindNotice || last.(event.Notice).Code != api.NoticeEnded {
		t.Fatalf("the log ends with %+v, not the session ending", last)
	}
}

// finishedCalls counts the model calls in a session's log that have an answer.
func (e *Env) finishedCalls(id event.SessionID) int {
	e.t.Helper()
	entries, err := sessionlog.NewStore(filepath.Join(e.Home, "sessions")).Peek(context.Background(), id, 0)
	if err != nil {
		e.t.Fatal(err)
	}
	done := map[event.ItemID]bool{}
	for _, entry := range entries {
		if call, ok := entry.Item.Body.(event.ModelCall); ok && call.Status != 0 {
			done[entry.Item.ID] = true
		}
	}
	return len(done)
}
