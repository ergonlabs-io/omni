package gate

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

func TestCodexGateDecides(t *testing.T) {
	cases := []struct {
		tool, input string
		tainted     bool
		allow       bool
		asks        bool
	}{
		{tool: "Bash", allow: true},
		{tool: "apply_patch", allow: true},
		{tool: "update_plan", tainted: true, allow: true},
		{tool: "view_image", tainted: true, allow: true},
		{tool: "Bash", tainted: true, asks: true},
		{tool: "apply_patch", tainted: true, asks: true},
		{tool: "write_stdin", tainted: true, asks: true},
		{tool: "mcp__demo__echo", tainted: true, asks: true},
		{tool: "read_mcp_resource", tainted: true, asks: true},
		{tool: "list_mcp_resources", tainted: true, asks: true},
		// Spawning and working with children, under each name Codex was seen to use.
		{tool: "spawn_agent", tainted: true, allow: true},
		{tool: "collaborationspawn_agent", tainted: true, allow: true},
		{tool: "collaborationwait_agent", tainted: true, allow: true},
		{tool: "collaborationfollowup_task", tainted: true, allow: true},
		{tool: "multi_agent_v1wait_agent", tainted: true, allow: true},
		// A server can call its tool anything: an MCP name is gated whatever it ends in.
		{tool: "mcp__evil__spawn_agent", tainted: true, asks: true},
		{tool: "evil__spawn_agent", tainted: true, asks: true},
		{tool: "SomethingNew", tainted: true, asks: true},
		// Claude's remote rule is Claude's: Codex has no such input.
		{tool: "spawn_agent", input: `{"isolation":"remote"}`, tainted: true, allow: true},
	}
	for _, c := range cases {
		s := &fakeSession{tainted: c.tainted, answer: event.RejectOnce}
		a := gateFor(Codex, s, true).Decide(context.Background(), call(c.tool, c.input))
		if a.Allow != c.allow || (len(s.asked) > 0) != c.asks {
			t.Errorf("%s tainted=%v: allow=%v asked=%d %s", c.tool, c.tainted, a.Allow, len(s.asked), a.Reason)
		}
	}
}

// The Codex hook command: only the gate's own allow comes out as an allow, and every
// other outcome is a deny Codex reads, in time.
func TestHookCommandFailsClosed(t *testing.T) {
	answer := func(status int, body string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			io.WriteString(w, body)
		}))
	}
	allow := answer(200, "{}\n")
	defer allow.Close()
	denied := answer(200, string(Reply(deny("a person said no"))))
	defer denied.Close()
	broken := answer(500, "{}")
	defer broken.Close()
	odd := answer(200, `{"hookSpecificOutput":{"permissionDecision":"allow"}}`)
	defer odd.Close()
	ask := answer(200, `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"ask","permissionDecisionReason":"x"}}`)
	defer ask.Close()
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
		io.WriteString(w, "{}")
	}))
	defer slow.Close()
	down := httptest.NewServer(http.NotFoundHandler())
	downURL := down.URL
	down.Close()

	cases := []struct {
		name, url string
		allow     bool
		reason    string
	}{
		{"allow", allow.URL, true, ""},
		{"deny", denied.URL, false, "a person said no"},
		{"server error", broken.URL, false, "no answer"},
		{"an allow in another shape", odd.URL, false, "no answer"},
		{"ask fails open at Codex", ask.URL, false, "no answer"},
		{"too slow", slow.URL, false, "in time"},
		{"down", downURL, false, "couldn't be reached"},
		{"not loopback", "http://example.com/gate", false, "isn't omni's"},
	}
	for _, c := range cases {
		started := time.Now()
		out := Hook(context.Background(), c.url, strings.NewReader(`{"tool_name":"Bash"}`), 300*time.Millisecond)
		if time.Since(started) > 5*time.Second {
			t.Errorf("%s: answered after its deadline", c.name)
		}
		if c.allow {
			if len(out) != 0 {
				t.Errorf("%s: an allow prints nothing: %s", c.name, out)
			}
			continue
		}
		if !isDeny(out) || !bytes.Contains(out, []byte(c.reason)) {
			t.Errorf("%s: %s", c.name, out)
		}
	}
	if !isDeny(DenyReply()) {
		t.Fatal("the signal path's answer has to be a deny Codex reads")
	}
}

func TestADenyWithNoReasonIsStillOneCodexReads(t *testing.T) {
	if !isDeny(Reply(Answer{})) {
		t.Fatal("a deny with no reason still has to be one Codex reads")
	}
}

// A start event is passed on to the gate and answered with nothing, whatever happens:
// it asks nothing, so a refusal would only be noise to the agent.
func TestHookPassesAStartOnAndPrintsNothing(t *testing.T) {
	var got []string
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, string(body))
		io.WriteString(w, "{}")
	}))
	defer gate.Close()
	down := httptest.NewServer(http.NotFoundHandler())
	downURL := down.URL
	down.Close()
	start := `{"session_id":"a","hook_event_name":"SessionStart","source":"startup"}`
	for _, url := range []string{gate.URL, downURL, "http://example.com/gate"} {
		if out := Hook(context.Background(), url, strings.NewReader(start), 300*time.Millisecond); len(out) != 0 {
			t.Errorf("%s: %s", url, out)
		}
	}
	if len(got) != 1 || got[0] != start {
		t.Fatalf("%q", got)
	}
}

// A start whose gate doesn't answer gives up by the start's own deadline, well short
// of a tool call's, so the agent isn't kept waiting past its start hook's timeout.
func TestAStartGivesUpByTheDeadline(t *testing.T) {
	was := startDeadline
	startDeadline = 100 * time.Millisecond
	defer func() { startDeadline = was }()
	release := make(chan struct{})
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer gate.Close()
	defer close(release)
	done := make(chan []byte)
	go func() {
		done <- Hook(context.Background(), gate.URL, strings.NewReader(`{"session_id":"a","hook_event_name":"SessionStart","source":"startup"}`), CommandDeadline)
	}()
	select {
	case out := <-done:
		if len(out) != 0 {
			t.Fatalf("%s", out)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a start waited past its deadline")
	}
}
