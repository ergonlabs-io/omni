package loop

import (
	"bufio"
	"context"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// deafServer is a process in a group of its own that takes no notice of being asked
// to stop, as an MCP server that ignores stdin closing might.
func deafServer(t *testing.T) event.ProcessRef {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", `trap '' TERM HUP; echo ready; while :; do sleep 1; done`)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); <-done })
	// The shell sets its traps up as it starts, and says so when it has.
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("the server never said it was ready: %q, %v", line, err)
	}
	ref, err := tools.Identify(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

// newRun is a session that starts, recovers what the last left, and stops. It waits
// for the record of the server it is told of to be closed, which recovery does last.
func (b *bench) newRun(last event.ItemID) {
	b.t.Helper()
	stop := b.start(b.session())
	b.waitFor("the record to close", func(entries []event.Entry) bool {
		return serverState(entries, last) == event.ServerStopped
	})
	if err := stop(); err != nil {
		b.t.Fatal(err)
	}
}

// logServer is what a run leaves on the log for a server it started.
func (b *bench) logServer(id event.ItemID, state string, ref event.ProcessRef) {
	b.t.Helper()
	item := event.Item{ID: id, Version: event.Version, Body: event.MCPServer{Server: "docs", State: state, Process: &ref}}
	if _, err := b.log.Append(context.Background(), b.lease.Epoch(), item); err != nil {
		b.t.Fatal(err)
	}
}

func serverState(entries []event.Entry, id event.ItemID) string {
	var out string
	for _, e := range entries {
		if s, ok := e.Item.Body.(event.MCPServer); ok && e.Item.ID == id {
			out = s.State
		}
	}
	return out
}

func groupRunning(pgid int) bool { return syscall.Kill(-pgid, 0) == nil }

// A server a dead run left is stopped by the next one, with the checks a command
// gets, and its record is closed so that the one after has nothing to find. The
// model is told nothing: a server belongs to no call.
func TestANewRunStopsAServerADeadRunLeft(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	ref := deafServer(t)
	b.logServer("mcp-server:docs:1", event.ServerRunning, ref)

	b.newRun("mcp-server:docs:1")
	if groupRunning(ref.PGID) {
		t.Fatal("the server is still running")
	}
	entries := b.entries()
	if got := serverState(entries, "mcp-server:docs:1"); got != event.ServerStopped {
		t.Fatalf("the record is %q", got)
	}
	for _, e := range entries {
		if _, ok := e.Item.Body.(event.Notice); ok && e.Item.Body.(event.Notice).Code == NoticeOutcomeUnknown {
			t.Fatalf("the model was told: %+v", e.Item.Body)
		}
	}
}

// Whatever now has a dead server's number isn't the server.
func TestANewRunLeavesAProcessThatTookAServersNumberAlone(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	ref := deafServer(t)
	ref.Start += "x"
	b.logServer("mcp-server:docs:1", event.ServerRunning, ref)

	b.newRun("mcp-server:docs:1")
	if !groupRunning(ref.PGID) {
		t.Fatal("a process that isn't the server was stopped")
	}
	if got := serverState(b.entries(), "mcp-server:docs:1"); got != event.ServerStopped {
		t.Fatalf("the record is %q", got)
	}
}

// A server that was closed cleanly is done, and isn't looked for.
func TestAClosedServerIsNotLookedFor(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	ref := deafServer(t)
	b.logServer("mcp-server:docs:1", event.ServerRunning, ref)
	b.logServer("mcp-server:docs:1", event.ServerStopped, ref)
	other := deafServer(t)
	b.logServer("mcp-server:docs:2", event.ServerRunning, other)

	b.newRun("mcp-server:docs:2")
	if groupRunning(other.PGID) {
		t.Fatal("the open one was left running")
	}
	if !groupRunning(ref.PGID) {
		t.Fatal("a closed server's group was signalled")
	}
}

// The transcript a compaction summarises, and the checks on what the session is
// doing, don't see a server record as work.
func TestAMCPServerRecordIsNotConversation(t *testing.T) {
	t.Parallel()
	record := func(seq uint64, state string) event.Entry {
		return event.Entry{Seq: seq, Item: event.Item{ID: "mcp-server:docs:1", Version: event.Version,
			Body: event.MCPServer{Server: "docs-server", State: state, Process: &event.ProcessRef{PGID: 4242, Start: "s"}}}}
	}
	user := event.Entry{Seq: 1, Item: event.Item{ID: "u", Version: event.Version,
		Body: event.UserMessage{Content: []event.Part{{Type: event.PartText, Text: "hello"}}, Source: event.SourceHuman}}}
	entries := []event.Entry{user, record(2, event.ServerRunning), record(3, event.ServerStopped)}

	text := string(renderSegment(entries, 1, 3))
	if strings.Contains(text, "docs-server") || strings.Contains(text, "4242") {
		t.Fatalf("a compaction would summarise it:\n%s", text)
	}
	if got := lastWork(entries); got != 0 {
		t.Fatalf("it counts as work done: %d", got)
	}
	if dangling(entries[:2]) {
		t.Fatal("a running server is a call left open")
	}
	var r Recovery
	for _, e := range entries[:2] {
		r.Add(e)
	}
	if r.Needed() {
		t.Fatal("a running server keeps the session busy")
	}
}

// A server whose main process has gone but whose group still runs something can't
// be shown to be stopped, so the session counts it as left running, as it does a
// command's: every later step asks.
func TestAServerThatCantBeShownStoppedIsLeftRunning(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	cmd := exec.Command("/bin/sh", "-c", `sleep 600 & echo ready; read _`)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pgid := cmd.Process.Pid
	t.Cleanup(func() { _ = syscall.Kill(-pgid, syscall.SIGKILL) })
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("the server never said it was ready: %q, %v", line, err)
	}
	ref, err := tools.Identify(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	in.Close()
	_ = cmd.Wait() // the main process ends, and its sleep stays in the group
	b.logServer("mcp-server:docs:1", event.ServerRunning, ref)

	// The record stays open, as the server can't be shown gone: what the run says
	// is the notice.
	stop := b.start(b.session())
	b.waitFor("the left-running notice", func(entries []event.Entry) bool {
		for _, e := range entries {
			if n, ok := e.Item.Body.(event.Notice); ok && n.Code == NoticeLeftRunning {
				return true
			}
		}
		return false
	})
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}
