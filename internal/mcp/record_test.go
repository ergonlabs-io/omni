package mcp

import (
	"errors"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// recorded is the session log, as far as a server's record goes.
type recorded struct {
	mu    sync.Mutex
	items map[event.ItemID]event.MCPServer
	order []event.ItemID
	fail  error
}

func (r *recorded) record(item event.Item) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		return r.fail
	}
	if r.items == nil {
		r.items = map[event.ItemID]event.MCPServer{}
	}
	if _, seen := r.items[item.ID]; !seen {
		r.order = append(r.order, item.ID)
	}
	r.items[item.ID] = item.Body.(event.MCPServer)
	return nil
}

// open is the servers a new run would find: the latest of each record is still going.
func (r *recorded) open() []event.MCPServer {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []event.MCPServer
	for _, id := range r.order {
		if c := r.items[id]; c.State == event.ServerRunning {
			out = append(out, c)
		}
	}
	return out
}

func recordingBench(t *testing.T, log *recorded, servers ...Server) *bench {
	t.Helper()
	b := newBench(t, servers...)
	b.servers.opts.Record = log.record
	return b
}

func alive(pgid int) bool { return syscall.Kill(-pgid, 0) == nil }

// A server that takes no notice of its stdin closing would be left running in its
// sandbox by a daemon that died. The log says which process it was, so the next run
// can stop it, and only it.
func TestARunningServerIsOnTheLogAndANewRunStopsIt(t *testing.T) {
	t.Parallel()
	var log recorded
	b := recordingBench(t, &log, fake(t, "a", "ignore-eof"))
	b.ok(`{"server":"a"}`)

	open := log.open()
	if len(open) != 1 || open[0].Process == nil || open[0].Process.PGID <= 1 || open[0].Process.Start == "" {
		t.Fatalf("the log has %+v", open)
	}
	ref := *open[0].Process
	if !alive(ref.PGID) {
		t.Fatal("the server isn't running")
	}

	// The daemon dies here: nothing closes the server, and the log is as it was.
	// What a new run does with that record is StopOrphan, with nothing else to go on.
	if got := tools.StopOrphan(ref, time.Second); got != tools.OrphanStopped {
		t.Fatalf("stopping the server: %v", got)
	}
	if alive(ref.PGID) {
		t.Fatal("the server is still running")
	}
	if got := tools.StopOrphan(ref, time.Second); got != tools.OrphanGone {
		t.Fatalf("a second look: %v", got)
	}
}

// A process that has taken the number of a server's group isn't the server.
func TestANewRunLeavesAReusedGroupAlone(t *testing.T) {
	t.Parallel()
	var log recorded
	b := recordingBench(t, &log, fake(t, "a", "ignore-eof"))
	b.ok(`{"server":"a"}`)
	ref := *log.open()[0].Process
	ref.Start += "x"
	if got := tools.StopOrphan(ref, time.Second); got != tools.OrphanGone || !alive(ref.PGID) {
		t.Fatalf("%v, alive %v", got, alive(ref.PGID))
	}
}

func TestACleanStopLeavesNothingForANewRunToFind(t *testing.T) {
	t.Parallel()
	var log recorded
	b := recordingBench(t, &log, fake(t, "a", "ignore-eof"), fake(t, "b"))
	b.ok(`{"server":"a"}`)
	b.ok(`{"server":"b"}`)
	if got := len(log.open()); got != 2 {
		t.Fatalf("%d servers on the log", got)
	}
	var refs []event.ProcessRef
	for _, c := range log.open() {
		refs = append(refs, *c.Process)
	}
	b.servers.Close()
	if open := log.open(); len(open) != 0 {
		t.Fatalf("left on the log: %+v", open)
	}
	for _, ref := range refs {
		if alive(ref.PGID) {
			t.Fatalf("group %d is still running", ref.PGID)
		}
	}
}

// What the log can't say is running isn't run: an unrecorded server would be one
// nobody could find again.
func TestAServerThatCannotBeLoggedDoesNotRun(t *testing.T) {
	t.Parallel()
	log := recorded{fail: errors.New("the log is closed")}
	b := recordingBench(t, &log, fake(t, "a", "ignore-eof"))
	b.refused(`{"server":"a"}`, "could not be logged")
}
