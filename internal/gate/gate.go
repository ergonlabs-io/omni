// Package gate is the taint gate for wrapped agents: the answer to a Claude Code or
// Codex PreToolUse hook, served by the launch process.
//
// Every tool call comes here, as the hook matches every tool. A table says which
// tools only read what is on the machine. The rest wait for a person's yes once the
// session is tainted, and when nobody could give one, because the daemon is down,
// they are refused. The answer is allow or deny and never ask, which fails open at
// Codex's hook. Allow says nothing more than "omni has no objection": the agent's own
// permissions, sandbox and settings still decide, so a person's config stays theirs.
//
// Nothing in a call can open the gate. A call's name picks the row, and its input is
// read only for what makes a spawn refused, a read that taints because it names a
// file outside the session's folders, and a command that taints because it asks to
// leave the agent's sandbox. What a model or a page wrote can make an answer stricter
// and never looser.
package gate

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// Timeouts, in the order they have to stay in. The agent's hook gives up at
// HookTimeout, and a hook that times out lets the tool run on both agents unless the
// gate said no first. So the hook command answers by CommandDeadline, and the
// gate itself by Deadline, which leaves the command time to pass the answer on.
const (
	HookTimeout     = 3600 * time.Second
	CommandDeadline = 3540 * time.Second
	Deadline        = 3500 * time.Second
)

// Session is what the gate needs from the session it guards: its launch process's
// writer.
type Session interface {
	// Tainted says the session has taken in untrusted content, as of now.
	Tainted() bool
	// Mark taints the session, once per reason and source however often it's asked.
	Mark(ctx context.Context, reason, source string) error
	// Ask puts a request on the session's log and waits for its answer. When ctx ends
	// first, the request is ended as nobody's yes.
	Ask(ctx context.Context, req event.ApprovalRequest) (event.ApprovalDecision, error)
}

// Config is one gate.
type Config struct {
	// Agent is the profile name, claude or codex, which picks the tool table.
	Agent string
	// Session is the session the gate guards.
	Session Session
	// DaemonUp says whether a person could be asked now. Nil means never.
	DaemonUp func() bool
	// Own is the MCP server name of omni's bridge in this launch, or "" when the bridge
	// is off.
	Own string
	// Browser is the MCP server name of omni's browser in this launch, or "" when the
	// person didn't turn it on.
	Browser string
	// Deadline bounds one call, approval and all. Zero means the package's Deadline.
	Deadline time.Duration
	// Dir is the folder the agent started in, which a relative path in a call is
	// from. "" is this process's.
	Dir string
	// Folders are the session's folders. A read that names a file outside them and
	// Dir, and outside the toolchains' caches, taints the session.
	Folders []string
	// Conversation is told the agent's conversation each call comes from, before the
	// call is decided, so a conversation an earlier session took untrusted content
	// into taints this one first. A call that names none is told with "", which
	// Conversation takes as one it can't tell. An error refuses the call. Nil for
	// nobody.
	// Marked is told after a call has marked the session, before the call is
	// allowed, so whatever else has to say the session is tainted does. An error
	// refuses the call. Nil for nobody.
	Marked       func(ctx context.Context) error
	Conversation func(ctx context.Context, id string) error
	// Started is told each SessionStart and SubagentStart the agent's hooks report:
	// a conversation starting, and how. Nil for nobody.
	Started func(ctx context.Context, s Start)
}

// Call is one hook call, as both agents send it. session_id is the agent's
// conversation, which only Config.Conversation and Config.Started read, and source
// how a SessionStart's conversation began. agent_id and the like aren't read: the
// gate is this launch's.
type Call struct {
	Event        string          `json:"hook_event_name"`
	Tool         string          `json:"tool_name"`
	Input        json.RawMessage `json:"tool_input"`
	Conversation string          `json:"session_id"`
	Source       string          `json:"source"`
	// Cwd is the folder the agent's tool runs in, where its hook says: Claude Code's
	// Bash keeps one across calls.
	Cwd string `json:"cwd,omitempty"`
}

// Start is a conversation the agent says is starting.
type Start struct {
	Conversation string
	// Source is how, for a SessionStart: startup, resume, clear, compact or fork.
	Source string
	// Subagent says it is a child the agent started, its own conversation (Codex's
	// SubagentStart).
	Subagent bool
}

// startDeadline bounds the hook command for a start event, whatever deadline it is
// given for a tool call. The agents give a start hook 30 seconds (profile's
// startHookTimeout). A variable for tests.
var startDeadline = 20 * time.Second

// Start events are the hook events that announce a conversation. They are told to
// Config.Started and answered with no objection: they ask nothing.
const (
	EventSessionStart  = "SessionStart"
	EventSubagentStart = "SubagentStart"
)

// startEvent says the hook event announces a conversation.
func startEvent(name string) bool { return name == EventSessionStart || name == EventSubagentStart }

// Answer is the gate's decision on a call.
type Answer struct {
	Allow bool
	// Reason goes to the model with a deny. It's omni's own words, never a call's.
	Reason string
}

func deny(why string) Answer { return Answer{Reason: "omni: " + why} }

// Decide answers a call. It is the whole of the gate's policy.
func (c *Config) Decide(ctx context.Context, call Call) Answer {
	if startEvent(call.Event) {
		if c.Started != nil && call.Conversation != "" {
			c.Started(ctx, Start{Conversation: call.Conversation, Source: call.Source, Subagent: call.Event == EventSubagentStart})
		}
		return Answer{Allow: true}
	}
	if call.Tool == "" {
		return deny("this call names no tool")
	}
	if call.Event != "" && call.Event != "PreToolUse" {
		return deny("omni's gate only answers PreToolUse")
	}
	t := classify(c.Agent, call.Tool, c.Own, c.Browser)
	if c.Conversation != nil {
		if err := c.Conversation(ctx, call.Conversation); err != nil {
			return deny("omni couldn't check what earlier sessions took into this conversation")
		}
	}
	tainted := c.Session.Tainted()
	up := func() bool { return c.DaemonUp != nil && c.DaemonUp() }

	if t.kind == spawn && tainted && c.Agent == Claude {
		if why := claudeSpawnRefused(call.Input); why != "" {
			return deny("this session has taken in untrusted content, and " + why)
		}
	}
	if t.kind == off {
		if c.Own == "" {
			// Without the bridge, the agent keeps its own browser tools:
			// they reach the network and read pages, so they are gated and taint.
			t = tool{kind: gated, taints: true, source: t.source}
		} else if c.Browser != "" {
			return deny("the agent's own browser and computer-use tools are off while the bridge is on; omni's browser is on for this session, so use that")
		} else {
			return deny("browser and computer-use tools are off while the bridge is on")
		}
	}
	if t.kind == ownBrowser {
		// omni's browser judges each step itself, asks a person through omni when its
		// rules say so, and marks the session with what a page said before the agent
		// sees it. Asking here as well would be a second question about the same
		// step, worded by nothing that knows what it does. It lives in the daemon, so
		// with the daemon down there is nothing to reach.
		if !up() {
			return deny("omni's daemon isn't running, so omni's browser can't be reached")
		}
		return Answer{Allow: true}
	}
	reason := "tool"
	if t.kind == safe && c.readsOutside(call) {
		t.taints, t.source = true, "file:"+call.Tool
	}
	if t.kind == gated && leavesSandbox(c.Agent, call) {
		t.taints, t.source = true, "bash:network"
	}
	if !t.taints && c.readsDownload(call) {
		d := tools.TaintDownloaded(call.Tool)
		t.taints, t.source, reason = true, d.Source, d.Reason
	}
	switch {
	case t.kind != gated && !tainted:
	case !up():
		if tainted {
			return deny("this session has taken in untrusted content, and omni's daemon isn't running to ask a person, so nothing runs")
		}
		return deny("omni's daemon isn't running, so only tools that read are allowed")
	case t.kind != gated:
	case tainted:
		if a := c.ask(ctx, call); !a.Allow {
			return a
		}
	}
	if t.taints {
		// Before the content can reach the model. A mark that can't be written lets
		// nothing in.
		if err := c.Session.Mark(ctx, reason, t.source); err != nil {
			return deny("this call would bring in untrusted content, and omni couldn't mark the session")
		}
		if c.Marked != nil {
			if err := c.Marked(ctx); err != nil {
				return deny("this call would bring in untrusted content, and omni couldn't note it against the agent's conversation")
			}
		}
	}
	return Answer{Allow: true}
}

// ask puts a tainted session's call to a person.
func (c *Config) ask(ctx context.Context, call Call) Answer {
	id, err := approvalID()
	if err != nil {
		return deny("omni couldn't ask a person about this call")
	}
	whole, ok := wholeCall(call.Input)
	if !ok {
		return deny("this session has taken in untrusted content, and this call is too large to show a person, so nothing runs")
	}
	limit := c.Deadline
	if limit <= 0 {
		limit = Deadline
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	d, err := c.Session.Ask(ctx, event.ApprovalRequest{
		ApprovalID: id,
		Subject:    event.Subject{Type: "tool", Tool: call.Tool, Command: whole, Wrapped: true},
		Title:      "Allow this call in a tainted session?",
		ReasonCode: event.ReasonPolicy,
		Options:    []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
	})
	switch {
	case err != nil && ctx.Err() != nil:
		return deny("this session has taken in untrusted content, and nobody answered in time")
	case err != nil:
		return deny("this session has taken in untrusted content, and omni couldn't ask a person")
	case d.Decision == event.AllowOnce:
		return Answer{Allow: true}
	}
	return deny("this session has taken in untrusted content, and a person didn't allow this call")
}

func approvalID() (event.ApprovalID, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return event.ApprovalID("gate-" + hex.EncodeToString(b)), nil
}

// maxShown is the largest call a person is asked about. A person says yes to all of
// a call, so all of it is shown, and one larger than this isn't asked about at all.
const maxShown = 256 << 10

// wholeCall is all of a call's input, as a person is shown it: every argument, not
// only the one that names what it does, as one the agent isn't shown can change what
// it does (Bash's dangerouslyDisableSandbox, Write's content). ok is false for one too
// large to show.
func wholeCall(input json.RawMessage) (string, bool) {
	var b bytes.Buffer
	if json.Compact(&b, input) != nil {
		b.Reset()
		b.Write(input)
	}
	if b.Len() > maxShown {
		return "", false
	}
	return b.String(), true
}

// maxCall is the most a hook call can be. Claude sends a whole file with Write.
const maxCall = 64 << 20

// Reply is the hook's answer, which both agents read: an allow says nothing, so the
// agent's own permissions go on to decide.
func Reply(a Answer) []byte {
	if a.Allow {
		return []byte("{}")
	}
	reason := a.Reason
	if strings.TrimSpace(reason) == "" {
		reason = "omni: denied"
	}
	data, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName":            "PreToolUse",
		"permissionDecision":       "deny",
		"permissionDecisionReason": reason,
	}})
	return data
}

// Server serves a gate over HTTP on loopback, at a path with a secret in it.
type Server struct {
	cfg  *Config
	ln   net.Listener
	http *http.Server
	path string

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// Listen starts a gate on 127.0.0.1 at a port of its own.
func Listen(cfg *Config) (*Server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("gate: %w", err)
	}
	secret := make([]byte, 16)
	if _, err := rand.Read(secret); err != nil {
		ln.Close()
		return nil, fmt.Errorf("gate: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{cfg: cfg, ln: ln, path: "/gate/" + hex.EncodeToString(secret), ctx: ctx, cancel: cancel}
	s.http = &http.Server{Handler: http.HandlerFunc(s.serve), ReadHeaderTimeout: 10 * time.Second}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		_ = s.http.Serve(ln)
	}()
	return s, nil
}

// URL is where the hook calls. The secret in it keeps a guess from reaching the gate,
// though anything that can read the agent's command line can read it.
func (s *Server) URL() string { return "http://" + s.ln.Addr().String() + s.path }

// Origin is the URL's scheme, host and port.
func (s *Server) Origin() string { return "http://" + s.ln.Addr().String() }

// Close stops the gate. A call still waiting gets a deny.
func (s *Server) Close() error {
	s.cancel()
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	err := s.http.Shutdown(ctx)
	s.wg.Wait()
	return err
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != s.path {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	answer := s.answer(ctx, r.Body)
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(Reply(answer))
}

func (s *Server) answer(ctx context.Context, body io.Reader) Answer {
	data, err := io.ReadAll(io.LimitReader(body, maxCall+1))
	if err != nil {
		return deny("omni couldn't read this call")
	}
	if len(data) > maxCall {
		return deny("this call is too large for omni's gate to read")
	}
	var call Call
	if err := json.Unmarshal(data, &call); err != nil {
		return deny("omni couldn't read this call")
	}
	return s.cfg.Decide(ctx, call)
}
