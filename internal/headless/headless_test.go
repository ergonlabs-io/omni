//go:build unix

package headless

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/headless/fakeagent"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// The test binary is the fake agent when a script starts it as one. Nothing here runs
// a real claude or codex.
func TestMain(m *testing.M) {
	if os.Getenv(fakeagent.Env) != "" {
		os.Exit(fakeagent.Main())
	}
	os.Exit(m.Run())
}

// leased is a log with its lease, as a host's is: whatever appends needn't know the
// epoch.
type leased struct {
	sessionlog.Log
	lease sessionlog.Lease
}

func (l leased) Append(ctx context.Context, _ uint64, item event.Item) (event.Entry, error) {
	return l.Log.Append(ctx, l.lease.Epoch(), item)
}

type harness struct {
	t     *testing.T
	log   leased
	agent string // the fake agent's record of what it read
	done  chan error
	ready chan struct{}
	stop  context.CancelFunc
}

func start(t *testing.T, kind Kind) *harness {
	t.Helper()
	dir := t.TempDir()
	store := sessionlog.NewStore(filepath.Join(dir, "sessions"))
	log, lease, err := store.Create(context.Background(), event.SessionMeta{ID: "ses_test", Kind: event.SessionKind("wrapped:" + string(kind)), Headless: true})
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, log: leased{log, lease}, agent: filepath.Join(dir, "agent.log"), done: make(chan error, 1), ready: make(chan struct{})}
	script := filepath.Join(dir, string(kind))
	if err := os.WriteFile(script, []byte(fakeagent.Script(os.Args[0], string(kind))), 0o700); err != nil {
		t.Fatal(err)
	}
	args, err := Args(kind, []string{"--add-dir=" + dir})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.stop = cancel
	var once sync.Once
	go func() {
		h.done <- Run(ctx, kind, Spec{
			Path: script, Args: args, Dir: dir, Log: h.log,
			Env:   append(os.Environ(), fakeagent.LogEnv+"="+h.agent),
			Label: map[Kind]string{Claude: "Claude Code", Codex: "Codex"}[kind],
			Login: map[Kind]string{Claude: "claude auth login", Codex: "codex login"}[kind],
			Ready: func() { once.Do(func() { close(h.ready) }) },
		})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-h.done:
		case <-time.After(20 * time.Second):
			t.Error("Run didn't return")
		}
		log.Close()
		lease.Release()
	})
	select {
	case <-h.ready:
	case err := <-h.done:
		t.Fatalf("Run returned before it was ready: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("not ready")
	}
	return h
}

func (h *harness) add(body event.Body) {
	h.t.Helper()
	id := event.ItemID("itm_c_" + randomHex())
	if _, err := h.log.Append(context.Background(), 0, event.Item{ID: id, Body: body}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) say(text string) {
	h.add(event.UserMessage{Content: []event.Part{{Type: event.PartText, Text: text}}, Source: event.SourceHuman})
}

func (h *harness) entries() []event.Entry {
	h.t.Helper()
	es, err := h.log.Read(context.Background(), 0, 0)
	if err != nil {
		h.t.Fatal(err)
	}
	return es
}

// waitFor waits for an entry that matches, and returns it.
func (h *harness) waitFor(what string, match func(event.Entry) bool) event.Entry {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, e := range h.entries() {
			if match(e) {
				return e
			}
		}
		time.Sleep(10 * time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
	}
	h.t.Fatalf("no %s on the log: %s", what, h.dump())
	return event.Entry{}
}

func (h *harness) dump() string {
	var b strings.Builder
	for _, e := range h.entries() {
		b.WriteString("\n  " + string(e.Item.Kind()) + " " + string(e.TurnID))
		if n, ok := e.Item.Body.(event.Notice); ok {
			b.WriteString(" " + n.Code + ": " + n.Text)
		}
		if m, ok := e.Item.Body.(event.AssistantMessage); ok {
			b.WriteString(": " + m.Content[0].Text)
		}
	}
	return b.String()
}

func notice(code string) func(event.Entry) bool {
	return func(e event.Entry) bool {
		n, ok := e.Item.Body.(event.Notice)
		return ok && n.Code == code
	}
}

func said(text string) func(event.Entry) bool {
	return func(e event.Entry) bool {
		m, ok := e.Item.Body.(event.AssistantMessage)
		return ok && len(m.Content) > 0 && m.Content[0].Text == text
	}
}

func (h *harness) agentRead() string {
	data, _ := os.ReadFile(h.agent)
	return string(data)
}

func each(t *testing.T, fn func(t *testing.T, kind Kind)) {
	for _, kind := range []Kind{Claude, Codex} {
		t.Run(string(kind), func(t *testing.T) { fn(t, kind) })
	}
}

func TestAMessageIsATurn(t *testing.T) {
	each(t, func(t *testing.T, kind Kind) {
		h := start(t, kind)
		h.say("hello")
		end := h.waitFor("turn_completed", notice(loop.NoticeTurnCompleted))
		reply := h.waitFor("the reply", said("hi: hello"))
		begun := h.waitFor("turn_started", notice(loop.NoticeTurnStarted))
		if end.TurnID == "" || reply.TurnID != end.TurnID || begun.TurnID != end.TurnID {
			t.Fatalf("turns: started %q, reply %q, ended %q", begun.TurnID, reply.TurnID, end.TurnID)
		}
		// A second message is a second turn.
		h.say("again")
		h.waitFor("the second reply", said("hi: again"))
		ends := 0
		for _, e := range h.entries() {
			if notice(loop.NoticeTurnCompleted)(e) {
				ends++
			}
		}
		if ends != 2 {
			t.Fatalf("%d turns ended: %s", ends, h.dump())
		}
	})
}

// The agent's own permission prompts go to the log, and what a client decides goes
// back to the agent.
func TestTheAgentsApprovalsReachTheLog(t *testing.T) {
	each(t, func(t *testing.T, kind Kind) {
		for _, allow := range []bool{true, false} {
			h := start(t, kind)
			h.say("ask")
			e := h.waitFor("an approval request", func(e event.Entry) bool { return e.Item.Kind() == event.KindApprovalRequest })
			req := e.Item.Body.(event.ApprovalRequest)
			if e.TurnID == "" || req.Subject.Command != map[Kind]string{Claude: `{"command":"ls"}`, Codex: "ls"}[kind] || !slices.Equal(req.Options, []event.ApprovalOption{event.AllowOnce, event.RejectOnce}) {
				t.Fatalf("request = %+v in turn %q", req, e.TurnID)
			}
			decision, want := event.RejectOnce, map[Kind]string{Claude: "told deny", Codex: "told decline"}[kind]
			if allow {
				decision, want = event.AllowOnce, map[Kind]string{Claude: "told allow", Codex: "told accept"}[kind]
			}
			h.add(event.ApprovalDecision{ApprovalID: req.ApprovalID, Decision: decision, By: "test"})
			h.waitFor(want, said(want))
			h.waitFor("turn_completed", notice(loop.NoticeTurnCompleted))
		}
	})
}

func TestAnInterruptEndsTheTurn(t *testing.T) {
	each(t, func(t *testing.T, kind Kind) {
		h := start(t, kind)
		h.say("wait")
		h.waitFor("the agent working", said("waiting"))
		h.add(event.Notice{Level: "info", Code: loop.NoticeInterrupt, Text: "interrupt requested"})
		h.waitFor("turn_interrupted", notice(loop.NoticeTurnInterrupted))
		// It can still take a message.
		h.say("hello")
		h.waitFor("the reply", said("hi: hello"))
	})
}

// A login that has gone is the agent's to say, and the log says what to run.
func TestAnExpiredLoginGivesTheCommand(t *testing.T) {
	each(t, func(t *testing.T, kind Kind) {
		h := start(t, kind)
		h.say("expired")
		h.waitFor("turn_failed", notice(loop.NoticeTurnFailed))
		e := h.waitFor("agent_signed_out", notice(NoticeSignedOut))
		login := map[Kind]string{Claude: "claude auth login", Codex: "codex login"}[kind]
		if text := e.Item.Body.(event.Notice).Text; !strings.Contains(text, "Run "+login+" in a terminal") {
			t.Fatalf("notice says %q", text)
		}
	})
}

func TestACancelStopsTheAgent(t *testing.T) {
	each(t, func(t *testing.T, kind Kind) {
		h := start(t, kind)
		h.say("wait")
		h.waitFor("the agent working", said("waiting"))
		h.add(event.Notice{Level: "info", Code: loop.NoticeCancelled, Text: "session cancelled"})
		select {
		case err := <-h.done:
			h.done <- err // for the cleanup
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("Run didn't return")
		}
		h.waitFor("turn_interrupted", notice(loop.NoticeTurnInterrupted))
		for _, e := range h.entries() {
			if notice(NoticeAgentExited)(e) {
				t.Fatalf("a cancel reads as the agent exiting: %s", h.dump())
			}
		}
	})
}

func TestToolCallsAreOnTheLog(t *testing.T) {
	h := start(t, Claude)
	h.say("tool")
	h.waitFor("read it", said("read it"))
	e := h.waitFor("a finished tool call", func(e event.Entry) bool {
		c, ok := e.Item.Body.(event.ToolCall)
		return ok && c.Status == event.ToolCompleted
	})
	call := e.Item.Body.(event.ToolCall)
	if call.Tool != "Read" || call.ToolKind != event.ToolKindRead || call.Title != "Read: /tmp/x" || string(call.RawOutput) != `"contents"` {
		t.Fatalf("call = %+v", call)
	}
}

// Claude Code runs as it is: omni's flags make it headless and send its permission
// prompts to the client, and nothing about its login is touched.
func TestTheAgentsArguments(t *testing.T) {
	h := start(t, Claude)
	h.say("hello")
	h.waitFor("the reply", said("hi: hello"))
	args := strings.SplitN(h.agentRead(), "\n", 2)[0]
	for _, want := range []string{"--print", "--input-format=stream-json", "--output-format=stream-json", "--permission-prompt-tool=stdio", "--add-dir="} {
		if !strings.Contains(args, want) {
			t.Errorf("%s isn't in %q", want, args)
		}
	}

	c := start(t, Codex)
	c.say("hello")
	c.waitFor("the reply", said("hi: hello"))
	args = strings.SplitN(c.agentRead(), "\n", 2)[0]
	if !strings.HasSuffix(args, " app-server") || !strings.Contains(args, "-c sandbox_workspace_write.writable_roots=[") || strings.Contains(args, "--add-dir") {
		t.Errorf("codex args %q", args)
	}
}

// An agent that exits on its own says so on the log.
func TestAnAgentThatExitsSaysSo(t *testing.T) {
	dir := t.TempDir()
	store := sessionlog.NewStore(filepath.Join(dir, "sessions"))
	log, lease, err := store.Create(context.Background(), event.SessionMeta{ID: "ses_exit", Kind: "wrapped:claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	defer log.Close()
	script := filepath.Join(dir, "claude")
	os.WriteFile(script, []byte("#!/bin/sh\necho 'something broke' >&2\nexit 3\n"), 0o700)
	// It left before taking a turn, so the run fails, and says so on the log too.
	err = Run(context.Background(), Claude, Spec{Path: script, Dir: dir, Log: leased{log, lease}, Label: "Claude Code", Login: "claude auth login"})
	if err == nil || !strings.Contains(err.Error(), "something broke") {
		t.Fatalf("Run returned %v, want the agent's exit", err)
	}
	es, _ := log.Read(context.Background(), 0, 0)
	for _, e := range es {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == NoticeAgentExited && strings.Contains(n.Text, "something broke") {
			return
		}
	}
	t.Fatalf("no agent_exited notice in %d entries", len(es))
}

// scripted runs Run against a shell script that stands in for the agent.
func scripted(t *testing.T, ctx context.Context, body string, ready func(log sessionlog.Log)) error {
	t.Helper()
	dir := t.TempDir()
	store := sessionlog.NewStore(filepath.Join(dir, "sessions"))
	log, lease, err := store.Create(context.Background(), event.SessionMeta{ID: "ses_script", Kind: "wrapped:claude", Headless: true})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	defer log.Close()
	script := filepath.Join(dir, "claude")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return Run(ctx, Claude, Spec{Path: script, Dir: dir, Log: leased{log, lease}, Label: "Claude Code", Login: "claude auth login", Ready: func() { ready(leased{log, lease}) }})
}

// An agent that is still printing when the session is cancelled must not make the
// stdout reader and the event loop disagree about the context. Run under -race, it
// fails if the reader reads a variable the loop rebinds.
func TestAnAgentThatPrintsAfterACancelIsNotARace(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var once sync.Once
	ready := func(sessionlog.Log) { once.Do(func() { time.AfterFunc(100*time.Millisecond, cancel) }) }
	body := "i=0\nwhile [ $i -lt 60 ]; do echo '{\"type\":\"system\"}'; i=$((i+1)); sleep 0.01; done\n"
	if err := scripted(t, ctx, body, ready); err != nil {
		t.Fatal(err)
	}
}

// A message bigger than a pipe, sent while the agent is busy printing and not reading,
// must not stop the output being drained: otherwise omni waits on the agent's input,
// the agent on its output, and nothing moves until the session is cancelled.
func TestABigMessageToABusyAgentIsDelivered(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := filepath.Join(t.TempDir(), "got")
	// Sleeps so the message is on the log first, prints more than the pipes and the
	// channel hold, and only then reads its input.
	body := "sleep 0.5\ni=0\nwhile [ $i -lt 3000 ]; do echo '{\"type\":\"system\",\"pad\":\"" + strings.Repeat("x", 200) + "\"}'; i=$((i+1)); done\n" +
		"head -n 1 | wc -c > " + out + "\n"
	ready := func(log sessionlog.Log) {
		go func() {
			big := strings.Repeat("y", 1<<20)
			_, _ = log.Append(context.Background(), 0, event.Item{ID: "itm_c_big", Body: event.UserMessage{Content: []event.Part{{Type: event.PartText, Text: big}}, Source: event.SourceHuman}})
		}()
	}
	done := make(chan error, 1)
	go func() { done <- scripted(t, ctx, body, ready) }()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if data, _ := os.ReadFile(out); strings.TrimSpace(string(data)) != "" {
			n, _ := strconv.Atoi(strings.TrimSpace(string(data)))
			if n < 1<<20 {
				t.Fatalf("the agent read %d bytes", n)
			}
			cancel()
			<-done
			return
		}
		time.Sleep(20 * time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
	}
	cancel()
	<-done
	t.Fatal("the message never reached the agent: stdin and stdout are waiting on each other")
}

// An agent's request IDs are its own and may repeat from one turn to the next, or
// after a restart. A second prompt with the same ID is a new question, not one the
// log has already answered.
func TestARepeatedRequestIDIsANewQuestion(t *testing.T) {
	each(t, func(t *testing.T, kind Kind) {
		h := start(t, kind)
		var first, req0 event.ApprovalID
		for i := 1; i <= 2; i++ {
			h.say("ask")
			var req event.ApprovalRequest
			deadline := time.Now().Add(10 * time.Second)
			if i == 2 {
				first = req0
			}
			for n := 0; ; {
				n = 0
				for _, e := range h.entries() {
					if r, ok := e.Item.Body.(event.ApprovalRequest); ok {
						if n++; n == i {
							req = r
						}
					}
				}
				if n >= i {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("no approval request %d: %s", i, h.dump())
				}
				time.Sleep(10 * time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
			}
			if i == 1 {
				req0 = req.ApprovalID
			} else if req.ApprovalID == first {
				t.Fatalf("both prompts are %q: the log's first answer to an ID is the only one that counts", first)
			}
			h.add(event.ApprovalDecision{ApprovalID: req.ApprovalID, Decision: event.AllowOnce, By: "test"})
			deadline = time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) {
				done := 0
				for _, e := range h.entries() {
					if notice(loop.NoticeTurnCompleted)(e) {
						done++
					}
				}
				if done == i {
					break
				}
				time.Sleep(10 * time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
			}
		}
		completed := 0
		for _, e := range h.entries() {
			if notice(loop.NoticeTurnCompleted)(e) {
				completed++
			}
		}
		if completed != 2 {
			t.Fatalf("%d turns completed: %s", completed, h.dump())
		}
	})
}

type failsToBegin struct{ protocol }

func (failsToBegin) begin(*runner) error { return errors.New("no") }

// runGoroutines is the IDs of the goroutines in a Run of this package right now.
func runGoroutines() map[string]bool {
	buf := make([]byte, 1<<20)
	out := map[string]bool{}
	for _, g := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
		if strings.Contains(g, "headless.(*runner).run.func") {
			out[strings.SplitN(g, " [", 2)[0]] = true
		}
	}
	return out
}

// An agent that couldn't be begun has been stopped and reaped, even when it has
// printed more than the reader can hand over. Nothing is left waiting to signal it
// stopGrace later.
func TestABeginThatFailsLeavesNothingToSignalTheAgent(t *testing.T) {
	dir := t.TempDir()
	store := sessionlog.NewStore(filepath.Join(dir, "sessions"))
	log, lease, err := store.Create(context.Background(), event.SessionMeta{ID: "ses_begin", Kind: "wrapped:claude", Headless: true})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	defer log.Close()
	script := filepath.Join(dir, "agent")
	body := "#!/bin/sh\ni=0\nwhile [ $i -lt 300 ]; do echo '{}'; i=$((i+1)); done\ncat >/dev/null\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	before := runGoroutines() // leftovers from other tests aren't this one's
	r := &runner{spec: Spec{Path: script, Dir: dir, Log: leased{log, lease}, Label: "Agent"}, p: failsToBegin{}, approvals: map[event.ApprovalID]func(bool){}}
	errc := make(chan error, 1)
	go func() { errc <- r.run(context.Background()) }()
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("begin's error was lost")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run didn't return: the reader is waiting to hand over a line")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		left := 0
		for id := range runGoroutines() {
			if !before[id] {
				left++
			}
		}
		if left == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d goroutines of run are still waiting to signal the agent", left)
		}
		time.Sleep(20 * time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
	}
}

type brokenPipe struct{}

func (brokenPipe) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

// Once the agent's input has failed, a later line says so, so a turn that can't be
// delivered fails rather than waiting for an answer.
func TestAWriteAfterAFailedWriteFails(t *testing.T) {
	o := newOutbox()
	go o.flush(brokenPipe{})
	if err := o.put([]byte("a\n")); err != nil {
		t.Fatal(err)
	}
	<-o.done
	if err := o.put([]byte("b\n")); err == nil {
		t.Fatal("put after a failed write returned no error")
	}
}

type slowWriter struct {
	mu  sync.Mutex
	got []string
}

func (w *slowWriter) Write(p []byte) (int, error) {
	time.Sleep(20 * time.Millisecond) // sleep: a slow writer is what this test sends
	w.mu.Lock()
	w.got = append(w.got, string(p))
	w.mu.Unlock()
	return len(p), nil
}

// What is queued when the agent is stopped still goes to it.
func TestQueuedLinesGoBeforeTheAgentIsStopped(t *testing.T) {
	o, w := newOutbox(), &slowWriter{}
	go o.flush(w)
	for _, l := range []string{"a\n", "b\n", "c\n"} {
		_ = o.put([]byte(l))
	}
	o.close(5 * time.Second)
	w.mu.Lock()
	defer w.mu.Unlock()
	if strings.Join(w.got, "") != "a\nb\nc\n" {
		t.Fatalf("written: %q", w.got)
	}
}

// A permission prompt with no turn to put it in is refused to the agent, and never
// reaches the log, where its ID would carry no turn.
func TestAnApprovalOutsideATurnIsRefused(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := filepath.Join(t.TempDir(), "got")
	body := `echo '{"type":"control_request","request_id":"perm-9","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"ls"},"tool_use_id":"t"}}'` +
		"\nhead -n 1 > " + out + "\n"
	done := make(chan error, 1)
	go func() { done <- scripted(t, ctx, body, func(sessionlog.Log) {}) }()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if data, _ := os.ReadFile(out); strings.Contains(string(data), `"deny"`) && strings.Contains(string(data), "perm-9") {
			cancel()
			<-done
			return
		}
		time.Sleep(20 * time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
	}
	cancel()
	<-done
	t.Fatal("the agent wasn't told no")
}

// An agent that dies at launch, whether with a failure status or without one, is a run
// that failed. One that leaves cleanly after its last turn is not.
func TestAnAgentThatDiesAtLaunchFailsTheRun(t *testing.T) {
	for name, body := range map[string]string{"failing": "exit 1\n", "clean but early": "exit 0\n"} {
		t.Run(name, func(t *testing.T) {
			if err := scripted(t, context.Background(), body, func(sessionlog.Log) {}); err == nil {
				t.Fatal("Run returned no error")
			}
		})
	}
}

func TestAnAgentThatLeavesAfterItsLastTurnIsNotAFailure(t *testing.T) {
	body := "head -n 1 >/dev/null\necho '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"ok\"}'\nexit 0\n"
	ready := func(log sessionlog.Log) {
		go func() {
			_, _ = log.Append(context.Background(), 0, event.Item{ID: "itm_c_one", Body: event.UserMessage{Content: []event.Part{{Type: event.PartText, Text: "hi"}}, Source: event.SourceHuman}})
		}()
	}
	if err := scripted(t, context.Background(), body, ready); err != nil {
		t.Fatalf("Run returned %v", err)
	}
}

// A turn queued behind a write that then fails is told, whichever side of the failure
// its line was queued on.
func TestAFailedWriteIsSignalled(t *testing.T) {
	o := newOutbox()
	go o.flush(brokenPipe{})
	_ = o.put([]byte("a\n"))
	select {
	case <-o.failed:
	case <-time.After(5 * time.Second):
		t.Fatal("a failed write wasn't signalled")
	}
	if o.failure() == nil {
		t.Fatal("no failure kept")
	}
}
