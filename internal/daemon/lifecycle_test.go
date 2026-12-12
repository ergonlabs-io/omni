package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

func say(text string) api.Input {
	return api.Input{Content: []event.Part{{Type: event.PartText, Text: text}}}
}

func hasNotice(t *testing.T, store sessionlog.Store, id event.SessionID, code string) bool {
	t.Helper()
	entries, err := store.Peek(context.Background(), id, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == code {
			return true
		}
	}
	return false
}

func TestForkOfACancelledSessionRuns(t *testing.T) {
	c, store, backend := nativeDaemon(t, anthropicReply("first", ""), anthropicReply("second", ""))
	input := say("one")
	created := nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{ClientMsgID: "c1", Path: folder(t), Model: "claude-test", Input: &input}).Session
	waitForState(t, c, created.ID, func(s api.Session) bool { return s.State == api.StateIdle && s.LastSeq > 5 })
	nativeCall[api.CancelResult](t, c, "session.cancel", api.CancelParams{SessionID: created.ID, ClientMsgID: "x"})

	fork := nativeCall[api.ForkResult](t, c, "session.fork", api.ForkParams{SessionID: created.ID, ClientMsgID: "f"}).Session
	if fork.State != api.StateIdle {
		t.Fatalf("fork state %q", fork.State)
	}
	nativeCall[api.SubmitResult](t, c, "session.submit", api.SubmitParams{SessionID: fork.ID, ClientMsgID: "m", Input: say("two")})

	pollUntil(nativeTimeout, 10*time.Millisecond, func() bool { return len(backend.Requests()) >= 2 })
	if got := len(backend.Requests()); got != 2 {
		t.Fatalf("%d model requests", got)
	}
	waitForState(t, c, fork.ID, func(s api.Session) bool { return s.State == api.StateIdle })
	if hasNotice(t, store, fork.ID, loop.NoticeCannotRun) {
		t.Fatal("the fork said it couldn't run")
	}
}

// server is a daemon's API over a home, which can be stopped and started again.
type server struct {
	srv    *api.Server
	client *api.Client
	stop   func()
}

// settled waits for the start to finish clearing up what the last daemon left, so a
// check that no model was asked sees all that the start does.
func (s *server) settled(t *testing.T) {
	t.Helper()
	select {
	case <-s.srv.Settled():
	case <-time.After(nativeTimeout):
		t.Fatal("the start never finished clearing up")
	}
}

func startServer(t *testing.T, home, url string, pick func(event.SessionMeta, string) (provider.Provider, error), opts ...func(*api.Config)) *server {
	t.Helper()
	root := filepath.Join(home, "sessions")
	store := sessionlog.NewStore(root)
	var srv *api.Server
	projects := NewProjects(home, func(id event.SessionID) sessionlog.Writer { return srv.Live(id) })
	cfg := api.Config{
		Sessions: store,
		Projects: projects,
		Native: &Native{
			Root: root,
			Provider: func(m event.SessionMeta) (provider.Provider, Reach, error) {
				p, err := pick(m, url)
				return p, Reach{}, err
			},
			Capacity: capacity.New(capacity.Options{}),
			Confine:  func(api.NativeSession) (Confinement, error) { return unconfined{t.TempDir()}, nil },
			Limits:   loop.Limits{Backoff: time.Millisecond, IdleTimeout: time.Hour},
		},
		Version: "test",
		Logger:  log.New(io.Discard, "", 0),
	}
	for _, o := range opts {
		o(&cfg)
	}
	srv = api.New(cfg)
	socket := filepath.Join(home, "s.sock")
	os.Remove(socket) // the last server's, if there was one
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	var stopped atomic.Bool
	stop := func() {
		if stopped.CompareAndSwap(false, true) {
			srv.Close()
			<-served
		}
	}
	t.Cleanup(stop)
	ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
	t.Cleanup(cancel)
	client, _, err := api.Dial(ctx, socket, api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: "test", ID: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	return &server{srv: srv, client: client, stop: stop}
}

// stalledReply is a response that goes quiet partway through, so its turn stays
// open until something hangs up.
func stalledReply() replaybackend.Exchange {
	x := anthropicReply("x", "")
	x.Response, _, _ = bytes.Cut(x.Response, []byte("event: content_block_stop"))
	x.Stall = true
	return x
}

func tempHome(t *testing.T) string {
	t.Helper()
	// A socket's path is short, and t.TempDir's isn't.
	home, err := os.MkdirTemp("", "omni-life")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	return home
}

func anthropicOnly(_ event.SessionMeta, url string) (provider.Provider, error) {
	return provider.NewAnthropic(provider.Options{BaseURL: url})
}

// A daemon that stops in the middle of a turn leaves it for a person. Carrying on
// costs money, and a restart can happen with nobody there.
func TestRestartWaitsForAPersonToCarryOn(t *testing.T) {
	home := tempHome(t)
	backend := replaybackend.Script(stalledReply(), anthropicReply("resumed", ""))
	upstream := httptest.NewServer(backend)
	t.Cleanup(upstream.Close)

	first := startServer(t, home, upstream.URL, anthropicOnly)
	input := say("go")
	created := nativeCall[api.SessionResult](t, first.client, "session.create", api.CreateSessionParams{ClientMsgID: "c1", Path: folder(t), Model: "claude-test", Input: &input}).Session
	if !pollUntil(nativeTimeout, 5*time.Millisecond, func() bool { return len(backend.Requests()) != 0 }) {
		t.Fatal("no request")
	}
	first.client.Close()
	first.stop()

	store := sessionlog.NewStore(filepath.Join(home, "sessions"))
	if hasNotice(t, store, created.ID, loop.NoticeTurnInterrupted) {
		t.Fatal("a stopping daemon interrupted the turn")
	}
	if hasNotice(t, store, created.ID, loop.NoticeTurnCompleted) {
		t.Fatal("the turn finished before the stop, so nothing here is resumed")
	}
	next := startServer(t, home, upstream.URL, anthropicOnly)
	waitForState(t, next.client, created.ID, func(s api.Session) bool {
		return s.State == api.StateIdle && s.LastTurn != nil && s.LastTurn.Outcome == api.TurnStopped
	})
	next.settled(t)
	if got := len(backend.Requests()); got != 1 {
		t.Fatalf("a restart asked the model: %d requests", got)
	}

	nativeCall[api.SessionResult](t, next.client, "session.resume", api.ResumeParams{SessionID: created.ID, ClientMsgID: "go-on"})
	if !pollUntil(nativeTimeout, 5*time.Millisecond, func() bool { return hasNotice(t, store, created.ID, loop.NoticeTurnCompleted) }) {
		t.Fatalf("not resumed; %d model requests", len(backend.Requests()))
	}
	if got := len(backend.Requests()); got != 2 {
		t.Fatalf("%d model requests", got)
	}
}

// A process lasts no longer than its daemon. The next one says so, can still read what
// it printed, and asks no model about it until someone is there.
func TestARestartLosesATaskAndKeepsItsOutput(t *testing.T) {
	home := tempHome(t)
	backend := replaybackend.Script(backgroundCall("echo before the restart; echo $$ > leader; sleep 300"), anthropicReply("started", ""), anthropicReply("it was lost", ""))
	upstream := httptest.NewServer(backend)
	t.Cleanup(upstream.Close)

	first := startServer(t, home, upstream.URL, anthropicOnly)
	input := say("go")
	workspace := folder(t)
	created := nativeCall[api.SessionResult](t, first.client, "session.create", api.CreateSessionParams{ClientMsgID: "c1", Path: workspace, Model: "claude-test", Input: &input}).Session
	waitTask(t, first.client, event.TaskRunning)
	waitForState(t, first.client, created.ID, func(s api.Session) bool { return s.State == api.StateIdle && s.LastSeq > 5 })
	var leader []byte
	if !pollUntil(nativeTimeout, 5*time.Millisecond, func() bool {
		leader, _ = os.ReadFile(filepath.Join(workspace, "leader"))
		return len(leader) != 0
	}) {
		t.Fatal("the command never ran")
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(leader)))
	if err != nil {
		t.Fatal(err)
	}
	first.client.Close()
	first.stop()
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("the process outlived its daemon: %v", err)
	}

	next := startServer(t, home, upstream.URL, anthropicOnly)
	waitTask(t, next.client, event.TaskLost)
	output := nativeCall[api.ReadOutputResult](t, next.client, "task.readOutput", api.ReadOutputParams{TaskID: backgroundTask})
	if output.Data != "before the restart\n" {
		t.Fatalf("%+v", output)
	}
	next.settled(t)
	if got := len(backend.Requests()); got != 2 {
		t.Fatalf("a restart asked the model: %d requests", got)
	}
}

// Input nobody answered may be old, so a restart doesn't send it to a model.
func TestRestartLeavesWaitingInputAlone(t *testing.T) {
	home := tempHome(t)
	backend := replaybackend.Script(anthropicReply("should not run", ""))
	upstream := httptest.NewServer(backend)
	t.Cleanup(upstream.Close)
	var broken atomic.Bool
	pick := func(m event.SessionMeta, url string) (provider.Provider, error) {
		if broken.Load() {
			return nil, fmt.Errorf("no credential for this model")
		}
		return anthropicOnly(m, url)
	}
	first := startServer(t, home, upstream.URL, pick)
	created := nativeCall[api.SessionResult](t, first.client, "session.create", api.CreateSessionParams{ClientMsgID: "c1", Path: folder(t), Model: "claude-test"}).Session
	broken.Store(true)
	nativeCall[api.SubmitResult](t, first.client, "session.submit", api.SubmitParams{SessionID: created.ID, ClientMsgID: "m", Input: say("go")})
	store := sessionlog.NewStore(filepath.Join(home, "sessions"))
	if !pollUntil(nativeTimeout, 5*time.Millisecond, func() bool { return hasNotice(t, store, created.ID, loop.NoticeCannotRun) }) {
		t.Fatal("no notice")
	}
	first.client.Close()
	first.stop()

	broken.Store(false)
	startServer(t, home, upstream.URL, pick).settled(t)
	if got := len(backend.Requests()); got != 0 {
		t.Fatalf("%d model requests", got)
	}
}

func lifecycleDaemon(t *testing.T, pick func(event.SessionMeta, string) (provider.Provider, error), script ...replaybackend.Exchange) (*api.Client, sessionlog.Store, *replaybackend.Backend) {
	t.Helper()
	home := tempHome(t)
	backend := replaybackend.Script(script...)
	upstream := httptest.NewServer(backend)
	t.Cleanup(upstream.Close)
	s := startServer(t, home, upstream.URL, pick)
	return s.client, sessionlog.NewStore(filepath.Join(home, "sessions")), backend
}

func TestForkToAnotherFamilySaysItCantRun(t *testing.T) {
	pick := func(m event.SessionMeta, url string) (provider.Provider, error) {
		if m.Model == "gpt-test" {
			return provider.NewOpenAI(provider.Options{BaseURL: url})
		}
		return provider.NewAnthropic(provider.Options{BaseURL: url})
	}
	c, store, _ := lifecycleDaemon(t, pick, anthropicReply("first", ""))
	input := say("one")
	created := nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{ClientMsgID: "c1", Path: folder(t), Model: "claude-test", Input: &input}).Session
	waitForState(t, c, created.ID, func(s api.Session) bool { return s.State == api.StateIdle && s.LastSeq > 5 })

	fork := nativeCall[api.ForkResult](t, c, "session.fork", api.ForkParams{SessionID: created.ID, ClientMsgID: "f", Model: "gpt-test"}).Session
	nativeCall[api.SubmitResult](t, c, "session.submit", api.SubmitParams{SessionID: fork.ID, ClientMsgID: "m", Input: say("two")})
	waitForNotice(t, store, fork.ID, loop.NoticeCannotRun)
}

func TestProviderFailureAtRunIsOnTheLog(t *testing.T) {
	var broken atomic.Bool
	pick := func(m event.SessionMeta, url string) (provider.Provider, error) {
		if broken.Load() {
			return nil, fmt.Errorf("no credential for this model")
		}
		return provider.NewAnthropic(provider.Options{BaseURL: url})
	}
	c, store, backend := lifecycleDaemon(t, pick, anthropicReply("first", ""))
	created := nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{ClientMsgID: "c1", Path: folder(t), Model: "claude-test"}).Session
	broken.Store(true)
	nativeCall[api.SubmitResult](t, c, "session.submit", api.SubmitParams{SessionID: created.ID, ClientMsgID: "m", Input: say("go")})
	waitForNotice(t, store, created.ID, loop.NoticeCannotRun)

	// The input is still there for when the problem is fixed.
	broken.Store(false)
	nativeCall[api.SessionResult](t, c, "session.resume", api.ResumeParams{SessionID: created.ID, ClientMsgID: "r"})
	if !pollUntil(nativeTimeout, 5*time.Millisecond, func() bool { return len(backend.Requests()) != 0 }) {
		t.Fatal("the input never ran")
	}
}

func waitForNotice(t *testing.T, store sessionlog.Store, id event.SessionID, code string) {
	t.Helper()
	if !pollUntil(nativeTimeout, 5*time.Millisecond, func() bool { return hasNotice(t, store, id, code) }) {
		t.Fatalf("no %s notice", code)
	}
}

// Runs that end by idling as input arrives must lose nothing.
func TestInputRacingAnIdleExitIsNotLost(t *testing.T) {
	c, store, _ := lifecycleDaemon(t, anthropicOnly, anthropicReply("ok", ""))
	created := nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{ClientMsgID: "c1", Path: folder(t), Model: "claude-test"}).Session
	for i := range 60 {
		nativeCall[api.SubmitResult](t, c, "session.submit", api.SubmitParams{SessionID: created.ID, ClientMsgID: fmt.Sprint("m", i), Input: say("go")})
		time.Sleep(time.Duration(i%7) * time.Millisecond) // sleep: the jitter varies where each input lands against the idle exit under test
	}
	var entries []event.Entry
	if !pollUntil(nativeTimeout, 10*time.Millisecond, func() bool {
		var err error
		if entries, err = store.Peek(context.Background(), created.ID, 0); err != nil {
			t.Fatal(err)
		}
		return !loop.HasWork(entries)
	}) {
		t.Fatalf("input stranded with no run; last seq %d", entries[len(entries)-1].Seq)
	}
}

// The error has to be the watcher's, with the socket removed well after startup.
func TestRemovedSocketAfterStartupIsTheWatchersError(t *testing.T) {
	home := testHome(t)
	p := PathsFor(home)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, home, quiet, 5*time.Millisecond, Options{}) }()
	waitFor(t, func() bool { return Ready(home) })
	time.Sleep(100 * time.Millisecond) // sleep: the socket must go well after startup (5 ms watch interval), which is what the test is about
	if err := os.Remove(p.Socket); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		want := "daemon: socket " + p.Socket + " was removed"
		if err == nil || err.Error() != want {
			t.Fatalf("got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still running")
	}
}
