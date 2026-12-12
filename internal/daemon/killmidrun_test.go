package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/apikeys"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/keychain/keychaintest"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// killChildEnv turns this test binary into a real daemon over the home it names, whose
// model is the upstream in killUpstreamEnv. The test kills it, which no in-process
// daemon can be made to survive.
const (
	killChildEnv    = "OMNI_TEST_KILL_DAEMON_HOME"
	killUpstreamEnv = "OMNI_TEST_KILL_DAEMON_UPSTREAM"
)

func daemonChild(home, upstream string) {
	newKeys = func(home string, seen func(string)) *apikeys.Store {
		keys := &apikeys.Store{Home: home, K: keychaintest.New(), Seen: seen}
		// A fake key added to the in-memory keychain, which is the only kind native
		// sessions use.
		if _, _, err := keys.Add(apikeys.Anthropic, "sk-ant-api03-"+"FAKE-kill-test-key", apikeys.Scope{All: true}); err != nil {
			fmt.Fprintln(os.Stderr, "adding the test key:", err)
		}
		return keys
	}
	familyBases = map[string]string{provider.FamilyAnthropic: upstream}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	err := Run(ctx, home, log.New(os.Stderr, "", 0))
	if errors.Is(err, ErrRunning) {
		os.Exit(3)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "daemon:", err)
		os.Exit(1)
	}
}

// startDaemonChild runs a daemon as a process of its own, and waits until it answers.
func startDaemonChild(t *testing.T, home, upstream string) (*exec.Cmd, *api.Client, *bytes.Buffer) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	var logs bytes.Buffer
	cmd.Stderr = &logs
	// Its HOME is a temp folder too, so nothing it or its sandbox does reaches the
	// person's own.
	cmd.Env = append(os.Environ(), killChildEnv+"="+home, killUpstreamEnv+"="+upstream, "HOME="+t.TempDir())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	var client *api.Client
	if !pollUntil(nativeTimeout, 20*time.Millisecond, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		c, _, err := api.Dial(ctx, PathsFor(home).Socket, api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: "test", ID: "test"}})
		if err != nil {
			return false
		}
		client = c
		return true
	}) {
		t.Fatalf("the daemon never answered: %s", logs.String())
	}
	t.Cleanup(func() { client.Close() })
	return cmd, client, &logs
}

// A daemon killed with SIGKILL in the middle of a turn leaves nothing a restart can't
// settle: the kernel drops its locks, so exactly one daemon runs at a time and the next
// starts; the turn that was open reads as stopped and no model is asked until a person
// says so; the next daemon writes under a newer epoch than the dead one's, which the
// dead one's can no longer write under; and the log stays one in seq order.
func TestAKilledDaemonLeavesWorkTheNextOneSettles(t *testing.T) {
	home := tempHome(t)
	backend := replaybackend.Script(stalledReply(), anthropicReply("back", ""))
	upstream := httptest.NewServer(backend)
	t.Cleanup(upstream.Close)

	first, c1, firstLogs := startDaemonChild(t, home, upstream.URL)
	input := say("go")
	created := nativeCall[api.SessionResult](t, c1, "session.create", api.CreateSessionParams{ClientMsgID: "c1", Path: folder(t), Model: "claude-test", Input: &input}).Session
	if !pollUntil(nativeTimeout, 5*time.Millisecond, func() bool { return len(backend.Requests()) == 1 }) {
		t.Fatalf("the turn never began: %s", firstLogs.String())
	}
	waitForState(t, c1, created.ID, func(s api.Session) bool { return s.State == api.StateRunning })

	// One writer: a second daemon on the same home is refused while the first lives.
	second := exec.Command(os.Args[0], "-test.run=^$")
	second.Env = append(os.Environ(), killChildEnv+"="+home, killUpstreamEnv+"="+upstream.URL)
	if err := second.Run(); exitCodeOf(err) != 3 {
		t.Fatalf("a second daemon over the same home: %v", err)
	}

	store := sessionlog.NewStore(filepath.Join(home, "sessions"))
	before, err := store.Peek(context.Background(), created.ID, 0)
	if err != nil || len(before) == 0 {
		t.Fatalf("log before the kill: %d entries, %v", len(before), err)
	}
	oldEpoch := before[len(before)-1].Epoch

	if err := first.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	first.Wait()
	c1.Close()

	// The kernel let go of what the dead daemon held, so the next one starts.
	next, c2, nextLogs := startDaemonChild(t, home, upstream.URL)
	s := waitForState(t, c2, created.ID, func(s api.Session) bool { return s.State != api.StateRunning })
	if s.State == api.StateRunning {
		t.Fatalf("still running: %+v", s)
	}
	// Settling closed the turn on its own: no model was asked.
	if got := len(backend.Requests()); got != 1 {
		t.Fatalf("%d model requests after the restart: %s", got, nextLogs.String())
	}
	// It carries on only when a person says so, and then the new daemon is the one
	// writing, under a newer epoch.
	nativeCall[api.SubmitResult](t, c2, "session.submit", api.SubmitParams{SessionID: created.ID, ClientMsgID: "m2", Input: say("again")})
	if !pollUntil(nativeTimeout, 5*time.Millisecond, func() bool {
		entries, err := store.Peek(context.Background(), created.ID, 0)
		return err == nil && len(backend.Requests()) == 2 && len(entries) > len(before) && entries[len(entries)-1].Epoch > oldEpoch
	}) {
		t.Fatalf("the new daemon never wrote: %s", nextLogs.String())
	}

	// Let go of the session, then check the fence and the log.
	next.Process.Signal(syscall.SIGTERM)
	next.Wait()
	entries, err := store.Peek(context.Background(), created.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i, e := range entries {
		if e.Seq != uint64(i+1) {
			t.Fatalf("entry %d has seq %d: the log is out of order or has a gap", i, e.Seq)
		}
		if i > 0 && e.Epoch < entries[i-1].Epoch {
			t.Fatalf("seq %d is from epoch %d after epoch %d: two writers", e.Seq, e.Epoch, entries[i-1].Epoch)
		}
	}
	lease, err := store.Acquire(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	if lease.Epoch() <= oldEpoch {
		t.Fatalf("epoch %d did not move past the dead daemon's %d", lease.Epoch(), oldEpoch)
	}
	l, err := store.Open(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	stale := event.Item{ID: "itm_stale", Body: event.Notice{Level: "info", Code: "stale", Text: "from the dead daemon"}}
	if _, err := l.Append(context.Background(), oldEpoch, stale); !errors.Is(err, sessionlog.ErrStaleEpoch) {
		t.Errorf("a write from the dead daemon's epoch: %v", err)
	}
}

// A command a session left running in the background when its daemon was killed is
// stopped by the next daemon, as it settles the session: the dead daemon can't, and
// nothing else knows the command is omni's.
//
// On Linux omni's own sandbox already ends a command with its daemon
// (--die-with-parent), and gives it a process ID that means nothing outside. So
// there the session runs with sandbox.external, where a command does outlive it.
func TestAKilledDaemonsBackgroundCommandIsStoppedByTheNextOne(t *testing.T) {
	home := tempHome(t)
	dir := folder(t)
	pidFile := filepath.Join(dir, "pid")
	backend := replaybackend.Script(
		anthropicToolCall(map[string]string{"command": "echo $$ > " + pidFile + " && exec sleep 300", "background": "true"}),
		stalledReply(),
	)
	upstream := httptest.NewServer(backend)
	t.Cleanup(upstream.Close)

	if runtime.GOOS == "linux" {
		if err := os.WriteFile(config.GlobalConfigPath(home), []byte("[sandbox]\nexternal = true\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A client is told no more than "internal error"; what went wrong is in the
	// daemon's log. Registered first, so it runs once the daemon has gone.
	var firstLogs *bytes.Buffer
	t.Cleanup(func() {
		if t.Failed() && firstLogs != nil {
			t.Logf("first daemon:\n%s", firstLogs.String())
		}
	})
	first, c1, logs := startDaemonChild(t, home, upstream.URL)
	firstLogs = logs
	input := say("go")
	created := nativeCall[api.SessionResult](t, c1, "session.create", api.CreateSessionParams{ClientMsgID: "c1", Path: dir, Model: "claude-test", Input: &input}).Session
	pid := 0
	if !pollUntil(nativeTimeout, 10*time.Millisecond, func() bool {
		b, err := os.ReadFile(pidFile)
		if err != nil {
			return false
		}
		_, err = fmt.Sscan(string(b), &pid)
		return err == nil && pid > 1
	}) {
		t.Fatalf("the background command never started: %s", firstLogs.String())
	}
	// The command is this test's to end whatever happens, but only while it is still
	// the sleep the session started. Its group is the bash call's, which the sleep
	// doesn't lead, so the sleep and its group are each ended.
	started, err := tools.Identify(pid)
	if err != nil {
		t.Fatalf("finding the command: %v", err)
	}
	group, err := syscall.Getpgid(pid)
	if err != nil {
		t.Fatalf("finding the command's group: %v", err)
	}
	t.Cleanup(func() {
		if now, err := tools.Identify(pid); err != nil || now != started {
			return
		}
		if group > 1 && group != syscall.Getpgrp() {
			syscall.Kill(-group, syscall.SIGKILL)
		}
		syscall.Kill(pid, syscall.SIGKILL)
	})
	// It was on the log, with its process, before the model was asked again.
	if !pollUntil(nativeTimeout, 5*time.Millisecond, func() bool { return len(backend.Requests()) == 2 }) {
		t.Fatalf("the turn never went on: %s", firstLogs.String())
	}

	if err := first.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	first.Wait()
	c1.Close()
	// The daemon's death alone doesn't end it: it is in a process group of its own.
	// sleep: staying alive can't be polled for, so it is given a moment to end.
	time.Sleep(200 * time.Millisecond)
	if syscall.Kill(pid, 0) != nil {
		t.Fatal("the command ended with the daemon, so this test shows nothing")
	}

	_, c2, nextLogs := startDaemonChild(t, home, upstream.URL)
	waitForState(t, c2, created.ID, func(s api.Session) bool { return s.State != api.StateRunning })
	if !pollUntil(nativeTimeout, 10*time.Millisecond, func() bool { return syscall.Kill(pid, 0) != nil }) {
		t.Fatalf("the command a killed daemon left is still running as %d: %s", pid, nextLogs.String())
	}
	if got := len(backend.Requests()); got != 2 {
		t.Fatalf("%d model requests after the restart", got)
	}
}

// helperRecorderEnv turns this test binary into an omni that writes down the helper
// process whose pid is its last argument in the folder this names, and then exits,
// as a daemon that dies leaves the record behind.
const helperRecorderEnv = "OMNI_TEST_RECORD_HELPER"

func recordHelper(dir, pid string) {
	n, err := strconv.Atoi(pid)
	if err != nil {
		os.Exit(2)
	}
	tools.NewHelpers(dir).Record("document worker", n)
	os.Exit(0)
}

// A document worker, script runner or OCR server a dead daemon left running is
// stopped by the next daemon as it starts: no session's log holds them.
func TestTheNextDaemonStopsTheHelpersADeadOneLeft(t *testing.T) {
	home := tempHome(t)
	helper := exec.Command("sleep", "300")
	helper.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		helper.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		helper.Process.Kill()
		<-exited
	})
	recorder := exec.Command(os.Args[0], "-test.run=^$", strconv.Itoa(helper.Process.Pid))
	recorder.Env = append(os.Environ(), helperRecorderEnv+"="+PathsFor(home).Helpers)
	if out, err := recorder.CombinedOutput(); err != nil {
		t.Fatalf("recording the helper: %v %s", err, out)
	}
	if refs, err := tools.NewHelpers(PathsFor(home).Helpers).Recorded(); err != nil || len(refs) != 1 {
		t.Fatalf("records: %v %v", refs, err)
	}

	_, _, logs := startDaemonChild(t, home, "http://127.0.0.1:1")
	select {
	case <-exited:
	case <-time.After(nativeTimeout):
		t.Fatalf("the helper a dead daemon left is still running: %s", logs.String())
	}
	if refs, err := tools.NewHelpers(PathsFor(home).Helpers).Recorded(); err != nil || len(refs) != 0 {
		t.Fatalf("records after the start: %v %v", refs, err)
	}
}

func exitCodeOf(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	if err == nil {
		return 0
	}
	return -1
}
