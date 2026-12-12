//go:build unix

package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/headless"
	"github.com/ergonlabs-io/omni/internal/headless/fakeagent"
	"github.com/ergonlabs-io/omni/internal/loop"
)

// headlessHome is a home whose claude and codex are fake ones, this test binary in
// another guise, with a mock model behind both and recording on. Nothing here is a
// real agent, a real login or a real model.
type headlessHome struct {
	home      string
	work      string
	agentLog  string // what the fake agents read
	signedOut string // a file whose being there signs them out
	calls     *atomic.Int64
}

func newHeadlessHome(t *testing.T) *headlessHome {
	t.Helper()
	h := &headlessHome{home: socketHome(t), calls: new(atomic.Int64)}
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h.work = work
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		h.calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"fake-model","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	t.Cleanup(upstream.Close)
	bin := t.TempDir()
	h.agentLog, h.signedOut = filepath.Join(bin, "agent.log"), filepath.Join(bin, "signed-out")
	conf := ""
	for _, kind := range []string{"claude", "codex"} {
		script := filepath.Join(bin, kind)
		if err := os.WriteFile(script, []byte(fakeagent.Script(os.Args[0], kind)), 0o700); err != nil {
			t.Fatal(err)
		}
		conf += fmt.Sprintf("[agents.%s]\nbinary = %q\nupstream = %q\nrecord.enabled = true\n", kind, script, upstream.URL)
	}
	if err := os.WriteFile(filepath.Join(h.home, "omni.conf"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	// The daemon passes its environment on to the launch process, and that to the agent.
	t.Setenv(fakeagent.LogEnv, h.agentLog)
	t.Setenv(fakeagent.SignedOutEnv, h.signedOut)
	return h
}

func create(c *api.Client, p api.CreateSessionParams) (api.Session, error) {
	var got api.SessionResult
	err := c.Call(context.Background(), "session.create", p, &got)
	return got.Session, err
}

func text(s string) *api.Input {
	return &api.Input{Content: []event.Part{{Type: event.PartText, Text: s}}}
}

func link(t *testing.T, c *api.Client, agent string) {
	t.Helper()
	if err := c.Call(context.Background(), "agent.link", api.AgentLinkParams{Agent: agent, Linked: true}, nil); err != nil {
		t.Fatal(err)
	}
}

func readAll(t *testing.T, c *api.Client, id event.SessionID) []event.Entry {
	t.Helper()
	var got api.ReadResult
	if err := c.Call(context.Background(), "session.read", api.ReadParams{SessionID: id}, &got); err != nil {
		t.Fatal(err)
	}
	return got.Entries
}

func waitEntry(t *testing.T, c *api.Client, id event.SessionID, what string, match func(event.Entry) bool) event.Entry {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		for _, e := range readAll(t, c, id) {
			if match(e) {
				return e
			}
		}
		if time.Now().After(deadline) {
			var kinds []string
			for _, e := range readAll(t, c, id) {
				k := string(e.Item.Kind())
				if n, ok := e.Item.Body.(event.Notice); ok {
					k += ":" + n.Code
				}
				kinds = append(kinds, k)
			}
			t.Fatalf("no %s on the log: %v", what, kinds)
		}
		// sleep: poll interval of a deadline-bounded poll; there is no event to wait on
		time.Sleep(20 * time.Millisecond)
	}
}

func replied(s string) func(event.Entry) bool {
	return func(e event.Entry) bool {
		m, ok := e.Item.Body.(event.AssistantMessage)
		return ok && len(m.Content) > 0 && m.Content[0].Text == s
	}
}

func hasNotice(code string) func(event.Entry) bool {
	return func(e event.Entry) bool {
		n, ok := e.Item.Body.(event.Notice)
		return ok && n.Code == code
	}
}

// A client starts Claude Code and Codex with no terminal, talks to each, interrupts
// and answers it, and cancels it, and its traffic goes through omni's proxy and onto
// the log as a terminal session's does.
func TestAClientStartsAWrappedSession(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
			h := newHeadlessHome(t)
			startServe(t, h.home)
			c := dialDaemon(t, h.home)
			ctx := context.Background()

			// Nobody has linked it, so it doesn't start.
			_, err := create(c, api.CreateSessionParams{ClientMsgID: "c0", Agent: agent, Path: h.work})
			if err == nil || !strings.Contains(err.Error(), api.CodeAgentNotReady) || !strings.Contains(err.Error(), "isn't linked") {
				t.Fatalf("unlinked: %v", err)
			}
			link(t, c, agent)

			s, err := create(c, api.CreateSessionParams{ClientMsgID: "c1", Agent: agent, Path: h.work, Name: "fixer", Input: text("call hello")})
			if err != nil {
				t.Fatal(err)
			}
			if s.Kind != event.SessionKind("wrapped:"+agent) || s.InputRefused != "" || s.FolderEnforcement != api.EnforcedByAgent || s.ProjectID == "" {
				t.Fatalf("session = %+v", s)
			}
			waitEntry(t, c, s.ID, "the reply", replied("hi: call hello"))
			waitEntry(t, c, s.ID, "turn_completed", hasNotice(loop.NoticeTurnCompleted))
			// Through the proxy, and recorded, as `omni claude` would be.
			waitEntry(t, c, s.ID, "the model call", func(e event.Entry) bool { return e.Item.Kind() == event.KindModelCall })
			if n := h.calls.Load(); n != 1 {
				t.Fatalf("%d calls reached the upstream", n)
			}

			// A retry of the create finds the session, and starts nothing.
			again, err := create(c, api.CreateSessionParams{ClientMsgID: "c1", Agent: agent, Path: h.work, Name: "fixer", Input: text("call hello")})
			if err != nil || again.ID != s.ID {
				t.Fatalf("retry: %v, %s and %s", err, again.ID, s.ID)
			}

			submit(t, c, s.ID, "m1", "again")
			waitEntry(t, c, s.ID, "the second reply", replied("hi: again"))

			submit(t, c, s.ID, "m2", "wait")
			waitEntry(t, c, s.ID, "the agent working", replied("waiting"))
			if err := c.Call(ctx, "session.interrupt", api.InterruptParams{SessionID: s.ID}, nil); err != nil {
				t.Fatal(err)
			}
			waitEntry(t, c, s.ID, "turn_interrupted", hasNotice(loop.NoticeTurnInterrupted))

			// The agent's own approval reaches the client, and the answer reaches it.
			submit(t, c, s.ID, "m3", "ask")
			var pending api.ListApprovalsResult
			waitUntil(t, "the approval", func() bool {
				if err := c.Call(ctx, "approval.list", api.ListApprovalsParams{SessionID: s.ID}, &pending); err != nil {
					t.Fatal(err)
				}
				return len(pending.Approvals) == 1
			})
			// Claude Code's request carries all of the call's input; Codex's, its command.
			if cmd := pending.Approvals[0].Request.Subject.Command; cmd != map[string]string{"claude": `{"command":"ls"}`, "codex": "ls"}[agent] {
				t.Fatalf("command %q", cmd)
			}
			if err := c.Call(ctx, "approval.decide", api.DecideParams{ApprovalID: pending.Approvals[0].Request.ApprovalID, ClientMsgID: "d1", Decision: event.AllowOnce}, nil); err != nil {
				t.Fatal(err)
			}
			waitEntry(t, c, s.ID, "the answer reaching the agent", replied(map[string]string{"claude": "told allow", "codex": "told accept"}[agent]))

			// A login that expires mid-session says what to run.
			submit(t, c, s.ID, "m4", "expired")
			e := waitEntry(t, c, s.ID, "agent_signed_out", hasNotice(headless.NoticeSignedOut))
			login := map[string]string{"claude": "claude auth login", "codex": "codex login"}[agent]
			if !strings.Contains(e.Item.Body.(event.Notice).Text, login) {
				t.Fatalf("notice %+v", e.Item.Body)
			}

			var cancelled api.CancelResult
			if err := c.Call(ctx, "session.cancel", api.CancelParams{SessionID: s.ID, ClientMsgID: "bye"}, &cancelled); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, "the launch process to go", func() bool { return h.liveOn(t, c, s.ID) == api.StateEnded })
			if err := c.Call(ctx, "session.submit", api.SubmitParams{SessionID: s.ID, ClientMsgID: "late", Input: *text("hello")}, nil); err == nil {
				t.Fatal("a cancelled session took a message")
			}
		})
	}
}

func (h *headlessHome) liveOn(t *testing.T, c *api.Client, id event.SessionID) string {
	t.Helper()
	var got api.SessionResult
	if err := c.Call(context.Background(), "session.get", api.SessionRef{SessionID: id}, &got); err != nil {
		t.Fatal(err)
	}
	return got.Session.State
}

// What stops an agent starting says what a person does about it, and omni does
// none of it.
func TestAWrappedSessionThatCantStartSaysWhatToRun(t *testing.T) {
	h := newHeadlessHome(t)
	// The serve child asks the agents afresh on every ask, rather than keep an
	// answer for a couple of seconds, so a change to them shows at once.
	t.Setenv("OMNI_TEST_AGENT_FRESH_FOR", "0s")
	startServe(t, h.home)
	c := dialDaemon(t, h.home)
	link(t, c, "claude")

	if err := os.WriteFile(h.signedOut, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := create(c, api.CreateSessionParams{ClientMsgID: "c1", Agent: "claude", Path: h.work})
	if err == nil || !strings.Contains(err.Error(), "run claude auth login in a terminal") {
		t.Fatalf("signed out: %v", err)
	}
	if data, _ := os.ReadFile(h.agentLog); strings.Contains(string(data), "stream-json") {
		t.Fatal("a signed-out agent was started")
	}

	conf, _ := os.ReadFile(filepath.Join(h.home, "omni.conf"))
	missing := strings.Replace(string(conf), "[agents.claude]\nbinary = ", "[agents.claude]\nbinary = \"/nonexistent/claude\"\n#", 1)
	os.WriteFile(filepath.Join(h.home, "omni.conf"), []byte(missing), 0o600)
	_, err = create(c, api.CreateSessionParams{ClientMsgID: "c2", Agent: "claude", Path: h.work})
	if err == nil || !strings.Contains(err.Error(), "isn't installed") || !strings.Contains(err.Error(), "claude auth login") {
		t.Fatalf("missing: %v", err)
	}

	_, err = create(c, api.CreateSessionParams{ClientMsgID: "c3", Agent: "codex", Path: h.work, Model: "gpt-5"})
	if err == nil || !strings.Contains(err.Error(), "picks its own model") {
		t.Fatalf("model: %v", err)
	}
	_, err = create(c, api.CreateSessionParams{ClientMsgID: "c4", Agent: "aider", Path: h.work})
	if err == nil {
		t.Fatal("an unknown agent started")
	}
}

// A daemon restart leaves the session running, and sends the agent nothing.
func TestARestartSpendsNothingOnAWrappedSession(t *testing.T) {
	h := newHeadlessHome(t)
	serve := startServe(t, h.home)
	c := dialDaemon(t, h.home)
	link(t, c, "claude")
	s, err := create(c, api.CreateSessionParams{ClientMsgID: "c1", Agent: "claude", Path: h.work, Input: text("call hello")})
	if err != nil {
		t.Fatal(err)
	}
	waitEntry(t, c, s.ID, "turn_completed", hasNotice(loop.NoticeTurnCompleted))
	c.Close()

	serve.Process.Signal(syscall.SIGTERM)
	serve.Wait()
	waitUntil(t, "the daemon to go", func() bool { return !daemon.Ready(h.home) })
	startServe(t, h.home)
	c = dialDaemon(t, h.home)
	// sleep: the new daemon's first sweep re-adopts the launch process in the serve child, and nothing outside it shows that pass is done
	time.Sleep(500 * time.Millisecond)
	if state := h.liveOn(t, c, s.ID); state != api.StateIdle {
		t.Fatalf("after a restart the session is %q", state)
	}
	data, _ := os.ReadFile(h.agentLog)
	if n := strings.Count(string(data), `"type":"user"`); n != 1 {
		t.Fatalf("the agent was sent %d messages", n)
	}
	if n := h.calls.Load(); n != 1 {
		t.Fatalf("%d model calls", n)
	}
	// It still answers the next daemon.
	submit(t, c, s.ID, "m1", "again")
	waitEntry(t, c, s.ID, "the reply", replied("hi: again"))
}
