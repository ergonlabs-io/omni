package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
)

const nativeTimeout = 15 * time.Second

func sse(typ, data string) string { return "event: " + typ + "\ndata: " + data + "\n\n" }

// anthropicReply is a response with one block: text, or a call to bash.
func anthropicReply(text, command string) replaybackend.Exchange {
	var b strings.Builder
	b.WriteString(sse("message_start", `{"type":"message_start","message":{"id":"m","model":"claude-test","usage":{"input_tokens":5,"output_tokens":1}}}`))
	stop := "end_turn"
	if command != "" {
		stop = "tool_use"
		input, _ := json.Marshal(map[string]string{"command": command})
		b.WriteString(sse("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"c1","name":"bash","input":{}}}`))
		b.WriteString(sse("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%q}}`, input)))
	} else {
		b.WriteString(sse("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`))
		b.WriteString(sse("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}`, text)))
	}
	b.WriteString(sse("content_block_stop", `{"type":"content_block_stop","index":0}`))
	b.WriteString(sse("message_delta", fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q},"usage":{"output_tokens":9}}`, stop)))
	b.WriteString(sse("message_stop", `{"type":"message_stop"}`))
	return replaybackend.Exchange{Header: http.Header{"Content-Type": {"text/event-stream"}}, Response: []byte(b.String())}
}

// anthropicToolCall is a response with one call to bash, with these arguments.
func anthropicToolCall(input map[string]string) replaybackend.Exchange {
	data, _ := json.Marshal(input)
	var b strings.Builder
	b.WriteString(sse("message_start", `{"type":"message_start","message":{"id":"m","model":"claude-test","usage":{"input_tokens":5,"output_tokens":1}}}`))
	b.WriteString(sse("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"c1","name":"bash","input":{}}}`))
	b.WriteString(sse("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%q}}`, data)))
	b.WriteString(sse("content_block_stop", `{"type":"content_block_stop","index":0}`))
	b.WriteString(sse("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`))
	b.WriteString(sse("message_stop", `{"type":"message_stop"}`))
	return replaybackend.Exchange{Header: http.Header{"Content-Type": {"text/event-stream"}}, Response: []byte(b.String())}
}

// nativeDaemon is the client protocol over a real socket, with sessions run by the
// real loop against a scripted model.
func nativeDaemon(t *testing.T, script ...replaybackend.Exchange) (*api.Client, sessionlog.Store, *replaybackend.Backend) {
	t.Helper()
	confine := func(api.NativeSession) (Confinement, error) { return unconfined{t.TempDir()}, nil }
	return nativeDaemonWith(t, confine, script...)
}

func nativeDaemonWith(t *testing.T, confine func(api.NativeSession) (Confinement, error), script ...replaybackend.Exchange) (*api.Client, sessionlog.Store, *replaybackend.Backend) {
	t.Helper()
	return nativeDaemonOn(t, confine, capacity.New(capacity.Options{}), nil, script...)
}

// nativeDaemonOn also says which limiter the daemon uses and what stands in front of
// the model, if anything.
func nativeDaemonOn(t *testing.T, confine func(api.NativeSession) (Confinement, error), limiter *capacity.Limiter, front func(http.Handler) http.Handler, script ...replaybackend.Exchange) (*api.Client, sessionlog.Store, *replaybackend.Backend) {
	t.Helper()
	return nativeDaemonSet(t, confine, limiter, front, nil, script...)
}

// nativeDaemonSet also says what config gives a session.
func nativeDaemonSet(t *testing.T, confine func(api.NativeSession) (Confinement, error), limiter *capacity.Limiter, front func(http.Handler) http.Handler, settings func(string) SessionSettings, script ...replaybackend.Exchange) (*api.Client, sessionlog.Store, *replaybackend.Backend) {
	t.Helper()
	return nativeDaemonFull(t, confine, limiter, front, settings, nil, script...)
}

// nativeDaemonPolicy is nativeDaemon with these rules.
func nativeDaemonPolicy(t *testing.T, rules func(context.Context, api.NativeSession) (policy.Engine, error), script ...replaybackend.Exchange) (*api.Client, sessionlog.Store, *replaybackend.Backend) {
	t.Helper()
	confine := func(api.NativeSession) (Confinement, error) { return unconfined{t.TempDir()}, nil }
	return nativeDaemonFull(t, confine, capacity.New(capacity.Options{}), nil, nil, rules, script...)
}

// nativeDaemonFull is what the others are made from.
func nativeDaemonFull(t *testing.T, confine func(api.NativeSession) (Confinement, error), limiter *capacity.Limiter, front func(http.Handler) http.Handler, settings func(string) SessionSettings, rules func(context.Context, api.NativeSession) (policy.Engine, error), script ...replaybackend.Exchange) (*api.Client, sessionlog.Store, *replaybackend.Backend) {
	t.Helper()
	home, err := os.MkdirTemp("", "omni-native")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })

	backend := replaybackend.Script(script...)
	var handler http.Handler = backend
	if front != nil {
		handler = front(handler)
	}
	upstream := httptest.NewServer(handler)
	t.Cleanup(upstream.Close)

	client, store := serveNative(t, home, io.Discard, &Native{
		Provider: func(event.SessionMeta) (provider.Provider, Reach, error) {
			p, err := provider.NewAnthropic(provider.Options{BaseURL: upstream.URL})
			return p, Reach{}, err
		},
		Capacity: limiter,
		Confine:  confine,
		Limits:   loop.Limits{Backoff: time.Millisecond, IdleTimeout: time.Hour},
		Settings: anyProject(settings),
		Policy:   rules,
	})
	return client, store, backend
}

// serveNative runs a daemon's API for native over a socket in home, logging to logs.
func serveNative(t *testing.T, home string, logs io.Writer, native *Native) (*api.Client, sessionlog.Store) {
	t.Helper()
	return serveNativeTuned(t, home, logs, native, nil)
}

// serveNativeTuned is serveNative with tune changing the API's config first.
func serveNativeTuned(t *testing.T, home string, logs io.Writer, native *Native, tune func(*api.Config)) (*api.Client, sessionlog.Store) {
	t.Helper()
	c, store, _ := serveNativeServer(t, home, logs, native, tune)
	return c, store
}

// serveNativeServer is serveNativeTuned, with the server, for what the daemon does on
// its own rather than for a client.
func serveNativeServer(t *testing.T, home string, logs io.Writer, native *Native, tune func(*api.Config)) (*api.Client, sessionlog.Store, *api.Server) {
	t.Helper()
	native.Root = filepath.Join(home, "sessions")
	nativeRoots.Store(t, native.Root)
	store := sessionlog.NewStore(native.Root)
	var srv *api.Server
	projects := NewProjects(home, func(id event.SessionID) sessionlog.Writer { return srv.Live(id) })
	cfg := api.Config{
		Sessions: store,
		Projects: projects,
		Names:    NewNames(home, store),
		Native:   native,
		Version:  "test",
		Logger:   log.New(logs, "", 0),
	}
	if tune != nil {
		tune(&cfg)
	}
	srv = api.New(cfg)
	socket := filepath.Join(home, "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	t.Cleanup(func() {
		srv.Close()
		<-served
	})

	ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
	t.Cleanup(cancel)
	client, _, err := api.Dial(ctx, socket, api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: "test", ID: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	return client, store, srv
}

// unconfined stands in for a session's sandbox: this test is about the protocol,
// and a test host may not be able to nest one.
type unconfined struct{ scratch string }

func (u unconfined) Scratch() string { return u.scratch }
func (unconfined) Close() error      { return nil }
func (unconfined) Confine(c tools.Command) (tools.Command, error) {
	return tools.Unconfined{}.Confine(c)
}
func (unconfined) CheckRead(string) error  { return nil }
func (unconfined) CheckWrite(string) error { return nil }
func (unconfined) Explain(string) string   { return "" }

func nativeCall[R any](t *testing.T, c *api.Client, method string, params any) R {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
	defer cancel()
	var out R
	if err := c.Call(ctx, method, params, &out); err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	return out
}

func waitForState(t *testing.T, c *api.Client, id event.SessionID, ok func(api.Session) bool) api.Session {
	t.Helper()
	var s api.Session
	if !pollUntil(nativeTimeout, 2*time.Millisecond, func() bool {
		s = nativeCall[api.SessionResult](t, c, "session.get", api.SessionRef{SessionID: id}).Session
		return ok(s)
	}) {
		t.Fatalf("timed out; session is %+v", s)
	}
	return s
}

// deleteWhenFree deletes a session that was just stopped, which takes a moment to let go.
func deleteWhenFree(t *testing.T, c *api.Client, id event.SessionID) {
	t.Helper()
	var err error
	if !pollUntil(nativeTimeout, 5*time.Millisecond, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
		defer cancel()
		err = c.Call(ctx, "session.delete", api.SessionRef{SessionID: id}, nil)
		return err == nil
	}) {
		t.Fatalf("session.delete: %v", err)
	}
}

func TestNativeSessionOverTheClientProtocol(t *testing.T) {
	c, store, backend := nativeDaemon(t, anthropicReply("", "touch ran"), anthropicReply("done", ""))
	workspace := folder(t)

	created := nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{
		ClientMsgID: "c1",
		Path:        workspace,
		Model:       "claude-test",
		Input:       &api.Input{Content: []event.Part{{Type: event.PartText, Text: "make a file"}}},
	}).Session

	waitForState(t, c, created.ID, func(s api.Session) bool { return s.State == api.StateIdle && s.LastSeq > 5 })
	if _, err := os.Stat(filepath.Join(workspace, "ran")); err != nil {
		t.Fatal(err)
	}
	if got := len(backend.Requests()); got != 2 {
		t.Fatalf("%d requests", got)
	}

	entries, err := store.Peek(context.Background(), created.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []event.Kind
	for _, e := range entries {
		kinds = append(kinds, e.Item.Kind())
	}
	// The session was ready before its input arrived.
	if kinds[0] != event.KindContextPrefix {
		t.Fatalf("log starts %v", kinds)
	}
	last := entries[len(entries)-1].Item.Body.(event.Notice)
	if last.Code != loop.NoticeTurnCompleted {
		t.Fatalf("log ends %+v", last)
	}
}

func askToEscalate() replaybackend.Exchange {
	return anthropicToolCall(map[string]string{"command": "touch ran", "escalate": "network", "justification": "it needs the registry"})
}

// waitingSession is a real session stopped at a real approval. The request comes
// from a real tool call, which is the whole of what a client needs to see.
func waitingSession(t *testing.T, c *api.Client, workspace string) (api.Session, event.ApprovalRequest) {
	t.Helper()
	s := nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{
		ClientMsgID: "c1",
		Path:        workspace,
		Model:       "claude-test",
		Input:       &api.Input{Content: []event.Part{{Type: event.PartText, Text: "make a file"}}},
	}).Session
	waitForState(t, c, s.ID, func(s api.Session) bool { return s.State == api.StateRequiresAction })
	list := nativeCall[api.ListApprovalsResult](t, c, "approval.list", api.ListApprovalsParams{SessionID: s.ID})
	if len(list.Approvals) != 1 {
		t.Fatalf("approvals %+v", list)
	}
	if _, err := os.Stat(filepath.Join(workspace, "ran")); err == nil {
		t.Fatal("it ran before anyone answered")
	}
	req := list.Approvals[0].Request
	// What a client is told is the daemon's, and what the agent said is apart from it.
	if req.Subject.Escalation != event.EscalateNetwork || req.ReasonCode != event.ReasonSandboxEscalation || req.Justification != "it needs the registry" {
		t.Fatalf("%+v", req)
	}
	return s, req
}

func decisionsIn(t *testing.T, store sessionlog.Store, id event.SessionID) []event.ApprovalDecision {
	t.Helper()
	entries, err := store.Peek(context.Background(), id, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []event.ApprovalDecision
	for _, e := range entries {
		if d, ok := e.Item.Body.(event.ApprovalDecision); ok {
			out = append(out, d)
		}
	}
	return out
}

func TestApprovedToolCallOverTheClientProtocol(t *testing.T) {
	c, store, _ := nativeDaemon(t, askToEscalate(), anthropicReply("done", ""))
	workspace := folder(t)
	s, req := waitingSession(t, c, workspace)

	nativeCall[api.SeqResult](t, c, "approval.decide", api.DecideParams{SessionID: s.ID, ApprovalID: req.ApprovalID, ClientMsgID: "d", Decision: event.AllowOnce})
	waitForState(t, c, s.ID, func(s api.Session) bool { return s.State == api.StateIdle })
	if _, err := os.Stat(filepath.Join(workspace, "ran")); err != nil {
		t.Fatal(err)
	}

	// One answer is one entry, and everything after it hears the same answer.
	got := decisionsIn(t, store, s.ID)
	if len(got) != 1 || got[0].ApprovalID != req.ApprovalID || got[0].Decision != event.AllowOnce {
		t.Fatalf("%+v", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
	defer cancel()
	err := c.Call(ctx, "approval.decide", api.DecideParams{SessionID: s.ID, ApprovalID: req.ApprovalID, ClientMsgID: "d2", Decision: event.RejectOnce}, nil)
	var refused *api.Error
	if !errors.As(err, &refused) || refused.Data.Code != api.CodeAlreadyDecided || refused.Data.Decision.Decision != event.AllowOnce {
		t.Fatalf("%v", err)
	}
}

func TestRejectedToolCallOverTheClientProtocol(t *testing.T) {
	c, store, backend := nativeDaemon(t, askToEscalate(), anthropicReply("I won't, then", ""))
	workspace := folder(t)
	s, req := waitingSession(t, c, workspace)

	nativeCall[api.SeqResult](t, c, "approval.decide", api.DecideParams{ApprovalID: req.ApprovalID, ClientMsgID: "d", Decision: event.RejectOnce})
	waitForState(t, c, s.ID, func(s api.Session) bool { return s.State == api.StateIdle })
	if _, err := os.Stat(filepath.Join(workspace, "ran")); err == nil {
		t.Fatal("it ran")
	}
	if got := decisionsIn(t, store, s.ID); len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	if !strings.Contains(string(backend.Requests()[1]), "not approved") {
		t.Fatalf("the model wasn't told: %s", backend.Requests()[1])
	}
}

func TestStopEndsTheApprovalForEveryClient(t *testing.T) {
	for name, stop := range map[string]func(c *api.Client, id event.SessionID){
		"interrupt": func(c *api.Client, id event.SessionID) {
			nativeCall[api.Empty](t, c, "session.interrupt", api.InterruptParams{SessionID: id})
		},
		"cancel": func(c *api.Client, id event.SessionID) {
			nativeCall[api.CancelResult](t, c, "session.cancel", api.CancelParams{SessionID: id, ClientMsgID: "x"})
		},
		// A person's stop is an interrupt, as far as a question waiting goes.
		"stop": func(c *api.Client, id event.SessionID) {
			nativeCall[api.StopResult](t, c, "session.stop", api.StopParams{SessionID: id, ClientMsgID: "x"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, store, _ := nativeDaemon(t, askToEscalate())
			workspace := folder(t)
			s, req := waitingSession(t, c, workspace)
			nativeCall[api.SubscribeResult](t, c, "session.subscribe", api.SubscribeParams{SessionID: s.ID})

			stop(c, s.ID)

			// A client that's following hears it from the log.
			for ended := false; !ended; {
				select {
				case n := <-c.Notifications():
					var p api.EntryParams
					if json.Unmarshal(n.Params, &p) != nil {
						continue
					}
					if d, ok := p.Entry.Item.Body.(event.ApprovalDecision); ok {
						ended = d.ApprovalID == req.ApprovalID && d.IsAutomatic
					}
				case <-time.After(nativeTimeout):
					t.Fatal("no decision reached the client")
				}
			}
			waitForState(t, c, s.ID, func(s api.Session) bool { return s.State != api.StateRequiresAction })
			list := nativeCall[api.ListApprovalsResult](t, c, "approval.list", api.ListApprovalsParams{SessionID: s.ID})
			if len(list.Approvals) != 0 {
				t.Fatalf("%+v", list)
			}

			// An answer that comes too late hears what happened.
			ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
			defer cancel()
			err := c.Call(ctx, "approval.decide", api.DecideParams{SessionID: s.ID, ApprovalID: req.ApprovalID, ClientMsgID: "d", Decision: event.AllowOnce}, nil)
			var refused *api.Error
			if !errors.As(err, &refused) || refused.Data.Code != api.CodeAlreadyDecided {
				t.Fatalf("%v", err)
			}
			if d := refused.Data.Decision; !d.IsAutomatic || d.Decision != event.RejectOnce || d.ReasonCode != event.ReasonTurnInterrupted {
				t.Fatalf("%+v", d)
			}
			if got := decisionsIn(t, store, s.ID); len(got) != 1 {
				t.Fatalf("%+v", got)
			}
			if _, err := os.Stat(filepath.Join(workspace, "ran")); err == nil {
				t.Fatal("it ran")
			}
		})
	}
}

func TestSessionThatCantBeSandboxedIsRefused(t *testing.T) {
	var calls atomic.Int32
	confine := func(api.NativeSession) (Confinement, error) {
		if calls.Add(1) == 1 {
			return unconfined{t.TempDir()}, nil
		}
		return nil, sandbox.ErrUnavailable
	}
	c, store, backend := nativeDaemonWith(t, confine, anthropicReply("done", ""))
	workspace := folder(t)

	created := nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{ClientMsgID: "c1", Path: workspace, Model: "claude-test"}).Session
	nativeCall[api.SubmitResult](t, c, "session.submit", api.SubmitParams{
		SessionID: created.ID, ClientMsgID: "m1", Input: api.Input{Content: []event.Part{{Type: event.PartText, Text: "go"}}},
	})

	var last event.Notice
	if !pollUntil(nativeTimeout, 2*time.Millisecond, func() bool {
		entries, err := store.Peek(context.Background(), created.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		last, _ = entries[len(entries)-1].Item.Body.(event.Notice)
		return last.Code == noticeSandbox
	}) {
		t.Fatal("the session never said why it isn't running")
	}
	if !strings.Contains(last.Text, sandbox.ErrUnavailable.Error()) {
		t.Fatalf("%+v", last)
	}
	if got := len(backend.Requests()); got != 0 {
		t.Fatalf("%d requests went out with no sandbox", got)
	}
}

func TestNativeSessionUnderTheRealSandbox(t *testing.T) {
	probe, err := sandbox.New(sandbox.Options{Policy: func() (sandbox.Policy, error) { return sandbox.Policy{}, nil }})
	if errors.Is(err, sandbox.ErrUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	probe.Close()

	c, _, _ := nativeDaemonWith(t, nil, anthropicReply("", "touch inside && touch /tmp/omni-native-test-outside; true"), anthropicReply("done", ""))
	workspace := folder(t)
	t.Cleanup(func() { os.Remove("/tmp/omni-native-test-outside") })
	created := nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{
		ClientMsgID: "c1", Path: workspace, Model: "claude-test",
		Input: &api.Input{Content: []event.Part{{Type: event.PartText, Text: "go"}}},
	}).Session
	waitForState(t, c, created.ID, func(s api.Session) bool { return s.State == api.StateIdle && s.LastSeq > 5 })
	if _, err := os.Stat(filepath.Join(workspace, "inside")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("/tmp/omni-native-test-outside"); err == nil {
		t.Fatal("a command wrote outside the session's folders")
	}
}

// A client going away doesn't end a run, so its request finishes and the slot goes
// back with it. A queued session reads as waiting_for_capacity meanwhile.
func TestAClientLeavingLeavesNoSlotHeld(t *testing.T) {
	limiter := capacity.New(capacity.Options{})
	account := limiter.Account(provider.FamilyAnthropic, 1)
	gate := make(chan struct{})
	open := sync.OnceFunc(func() { close(gate) })
	front := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-gate
			next.ServeHTTP(w, r)
		})
	}
	confine := func(api.NativeSession) (Confinement, error) { return unconfined{t.TempDir()}, nil }
	c, _, backend := nativeDaemonOn(t, confine, limiter, front, anthropicReply("one", ""), anthropicReply("two", ""))
	t.Cleanup(open) // a failure mustn't leave the server waiting at the gate

	start := func(name string) event.SessionID {
		return nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{
			ClientMsgID: name,
			Path:        folder(t),
			Model:       "claude-test",
			Input:       &api.Input{Content: []event.Part{{Type: event.PartText, Text: "go"}}},
		}).Session.ID
	}
	start("first")
	if !pollUntil(nativeTimeout, time.Millisecond, func() bool { return account.Running() == 1 }) {
		t.Fatal("the first run never started")
	}
	second := start("second")
	waitForState(t, c, second, func(s api.Session) bool { return s.State == api.StateWaiting })

	c.Close()
	open()

	if !pollUntil(nativeTimeout, time.Millisecond, func() bool {
		return len(backend.Requests()) >= 2 && account.Running() == 0 && account.Waiting() == 0
	}) {
		t.Fatalf("%d request(s), %d running, %d waiting", len(backend.Requests()), account.Running(), account.Waiting())
	}
}

type familyOnly struct{ provider.Provider }

func (familyOnly) Family() string { return "fake" }

func TestASessionGetsTheDaemonsLauncher(t *testing.T) {
	launcher := firstparty.New(firstparty.Options{})
	n := &Native{FirstParty: launcher, Capacity: capacity.New(capacity.Options{})}
	// A view of it, for the session's project: see TestASessionsBrowserIsForItsProject.
	got := n.config(api.NativeSession{}, familyOnly{}, Reach{}, nil, nil, nil, "").FirstParty
	if got == nil || !slices.Equal(got.Enabled(), launcher.Enabled()) {
		t.Fatalf("got %v", got)
	}
}

// backgroundCall is a response that starts one command in the background.
func backgroundCall(command string) replaybackend.Exchange {
	data, _ := json.Marshal(map[string]any{"command": command, "background": true})
	var b strings.Builder
	b.WriteString(sse("message_start", `{"type":"message_start","message":{"id":"m","model":"claude-test","usage":{"input_tokens":5,"output_tokens":1}}}`))
	b.WriteString(sse("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"c1","name":"bash","input":{}}}`))
	b.WriteString(sse("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%q}}`, data)))
	b.WriteString(sse("content_block_stop", `{"type":"content_block_stop","index":0}`))
	b.WriteString(sse("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`))
	b.WriteString(sse("message_stop", `{"type":"message_stop"}`))
	return replaybackend.Exchange{Header: http.Header{"Content-Type": {"text/event-stream"}}, Response: []byte(b.String())}
}

const backgroundTask = event.TaskID("bash-c1")

// waitTask waits for the session's task to reach a state.
func waitTask(t *testing.T, c *api.Client, state event.TaskState) {
	t.Helper()
	var res api.TaskResult
	var err error
	if !pollUntil(nativeTimeout, 5*time.Millisecond, func() bool {
		res = api.TaskResult{}
		err = c.Call(context.Background(), "task.get", api.TaskRef{TaskID: backgroundTask}, &res)
		return err == nil && res.Task.State == state
	}) {
		t.Fatalf("task is %q, want %q: %v", res.Task.State, state, err)
	}
}

// taskDaemon runs a session whose model starts one background command, and returns
// once it is running.
func taskDaemon(t *testing.T, command string) *api.Client {
	t.Helper()
	c, _, _ := nativeDaemon(t, backgroundCall(command), anthropicReply("started", ""), anthropicReply("heard", ""), anthropicReply("heard", ""))
	input := say("go")
	nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{ClientMsgID: "c1", Path: folder(t), Model: "claude-test", Input: &input})
	waitTask(t, c, event.TaskRunning)
	return c
}

func readTask(t *testing.T, c *api.Client, offset int64) api.ReadOutputResult {
	t.Helper()
	return nativeCall[api.ReadOutputResult](t, c, "task.readOutput", api.ReadOutputParams{TaskID: backgroundTask, Offset: offset})
}

func taskRefused(t *testing.T, err error, code string) {
	t.Helper()
	var refused *api.Error
	if !errors.As(err, &refused) || refused.Data.Code != code {
		t.Fatalf("err %v, want %s", err, code)
	}
}

func TestClientsCanTalkToATask(t *testing.T) {
	c := taskDaemon(t, `while read line; do echo "got $line"; done`)
	write := api.WriteStdinParams{TaskID: backgroundTask, ClientMsgID: "w1", Data: "hello\n"}
	for range 2 { // the same write twice is a retry
		if err := c.Call(context.Background(), "task.writeStdin", write, nil); err != nil {
			t.Fatalf("write_stdin: %v", err)
		}
	}
	var res api.ReadOutputResult
	if !pollUntil(nativeTimeout, 5*time.Millisecond, func() bool {
		res = readTask(t, c, 0)
		return strings.Contains(res.Data, "\n")
	}) {
		t.Fatal("no answer")
	}
	if res.Data != "got hello\n" || res.NextOffset != int64(len(res.Data)) {
		t.Fatalf("%+v", res)
	}
	if rest := readTask(t, c, 4); rest.Data != "hello\n" {
		t.Fatalf("%+v", rest)
	}

	if err := c.Call(context.Background(), "task.cancel", api.TaskRef{TaskID: backgroundTask}, nil); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	waitTask(t, c, event.TaskKilled)
	// It's gone, and what it said isn't.
	if rest := readTask(t, c, 0); rest.Data != "got hello\n" {
		t.Fatalf("%+v", rest)
	}
	err := c.Call(context.Background(), "task.writeStdin", api.WriteStdinParams{TaskID: backgroundTask, ClientMsgID: "w2", Data: "x"}, nil)
	taskRefused(t, err, api.CodeNotFound)
	taskRefused(t, c.Call(context.Background(), "task.cancel", api.TaskRef{TaskID: backgroundTask}, nil), api.CodeNotFound)
}

func TestAClientReusingAWriteKeyIsTold(t *testing.T) {
	c := taskDaemon(t, "cat")
	if err := c.Call(context.Background(), "task.writeStdin", api.WriteStdinParams{TaskID: backgroundTask, ClientMsgID: "w", Data: "a\n"}, nil); err != nil {
		t.Fatal(err)
	}
	err := c.Call(context.Background(), "task.writeStdin", api.WriteStdinParams{TaskID: backgroundTask, ClientMsgID: "w", Data: "b\n"}, nil)
	taskRefused(t, err, api.CodeClientMsgReuse)
}

func TestATasksFilesAreOutOfTheSessionsReach(t *testing.T) {
	c, store, _ := nativeDaemon(t, backgroundCall("echo hi; sleep 300"), anthropicReply("started", ""))
	input := say("go")
	created := nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{ClientMsgID: "c1", Path: folder(t), Model: "claude-test", Input: &input}).Session
	waitTask(t, c, event.TaskRunning)
	entries, err := store.Peek(context.Background(), created.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if call, ok := e.Item.Body.(event.ToolCall); ok && strings.Contains(string(call.RawOutput), "outputFile") {
			t.Fatalf("a path to the output reached the model: %s", call.RawOutput)
		}
	}
}

// anyProject is settings that are the same in every project, or none.
func anyProject(settings func(string) SessionSettings) func(event.ProjectID, string) SessionSettings {
	if settings == nil {
		return nil
	}
	return func(_ event.ProjectID, model string) SessionSettings { return settings(model) }
}

// A session's commands are kept out of the home the daemon serves, wherever it is,
// not only out of the one the environment names.
func TestASessionsSandboxHidesTheDaemonsOwnHome(t *testing.T) {
	ctx := context.Background()
	home := folder(t)
	store := sessionlog.NewStore(filepath.Join(home, "sessions"))
	log, lease, err := store.Create(ctx, event.SessionMeta{ID: "ses_floor", Kind: "native", CreatedAtMs: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	defer lease.Release()
	// The folder above the home is the session's to read, so only the floor hides it.
	meta := event.SessionMeta{ID: "ses_floor", Folders: []event.Folder{ro(filepath.Dir(home))}}
	n := &Native{Root: filepath.Join(home, "sessions"), OmniHome: home, ScratchRoot: t.TempDir()}
	sb, err := n.confine(api.NativeSession{Meta: meta, Log: log, Lease: lease})
	if err != nil {
		t.Skipf("no sandbox here: %v", err)
	}
	defer sb.Close()
	if err := sb.CheckRead(filepath.Join(home, "secret")); err == nil {
		t.Error("a command can read the daemon's home")
	}
}
