package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

// The fake is an append-only log and scripted model, not a second projection.
// It never reads a home, credentials or a workspace file, or starts an agent.
type fakeBackend struct {
	mu        sync.Mutex
	entries   []event.Entry
	script    []event.Entry
	changed   chan struct{}
	decisions []api.DecideParams
	calls     []string
	starts    []uint64
	kind      event.SessionKind
	authErr   error
	decideErr error
	token     string
	gapAt     uint64
	gapUsed   bool
	decision  chan struct{}
	cancel    bool
	model     string // the session's model, "claude-a" until session.setModel
	modelsErr error  // what session.models fails with, if set
}

func fake(t *testing.T) *fakeBackend {
	t.Helper()
	return &fakeBackend{changed: make(chan struct{}), kind: api.NativeKind, decision: make(chan struct{}, 8), token: "fake-token"}
}
func copyResult(out, src any) { b, _ := json.Marshal(src); _ = json.Unmarshal(b, out) }
func (b *fakeBackend) meta() api.Session {
	return api.Session{ID: "s", Kind: b.kind, LastSeq: uint64(len(b.entries)), Name: "synthetic", Folders: []event.Folder{{Path: "/project"}}}
}
func (b *fakeBackend) append(e event.Entry) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e.Seq = uint64(len(b.entries) + 1)
	e.SessionID = "s"
	b.entries = append(b.entries, e)
	close(b.changed)
	b.changed = make(chan struct{})
}
func (b *fakeBackend) Call(ctx context.Context, method string, p, out any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, method)
	switch method {
	case "session.create", "session.get":
		copyResult(out, api.SessionResult{Session: b.meta()})
	case "session.list":
		copyResult(out, api.ListSessionsResult{Sessions: []api.Session{b.meta()}})
	case "session.read":
		q := p.(api.ReadParams)
		from := q.From
		if from == 0 {
			from = 1
		}
		end := min(len(b.entries), int(from-1)+q.Limit)
		if int(from-1) > end {
			return errors.New("invalid cursor")
		}
		copyResult(out, api.ReadResult{Entries: b.entries[from-1 : end], Next: uint64(end + 1)})
	case "session.submit":
		copyResult(out, api.SubmitResult{Accepted: true, Seq: uint64(len(b.entries) + 1)})
		script := append([]event.Entry(nil), b.script...)
		go func() {
			for _, e := range script {
				b.mu.Lock()
				cancelled := b.cancel
				b.mu.Unlock()
				if cancelled {
					return
				}
				b.append(e)
				if _, ok := e.Item.Body.(event.ApprovalRequest); ok {
					select {
					case <-b.decision:
					case <-ctx.Done():
						return
					}
				}
			}
		}()
	case "session.models":
		if b.modelsErr != nil {
			return b.modelsErr
		}
		if b.kind != api.NativeKind {
			copyResult(out, api.SessionModelsResult{Reason: "picks its own model", Agent: string(b.kind)})
			break
		}
		current := b.model
		if current == "" {
			current = "claude-a"
		}
		copyResult(out, api.SessionModelsResult{Current: current, Switchable: true, Backend: "gw",
			Models:    []api.ModelInfo{{Model: "claude-a", Provider: "gw"}, {Model: "claude-b", Provider: "gw"}},
			Providers: []api.ModelProvider{{Name: "gw", Label: "gw"}}})
	case "session.setModel":
		q := p.(api.SetSessionModelParams)
		if q.Model == "claude-banned" {
			return errors.New("not_permitted: the organization's policy doesn't allow the model claude-banned")
		}
		from := b.model
		b.model = q.Model
		copyResult(out, api.SessionResult{Session: b.meta()})
		go b.append(event.Entry{Item: event.Item{ID: "switch", Body: event.Notice{Level: "info", Code: event.NoticeModelSwitched, Text: "switched",
			Switch: &event.ModelSwitch{From: from, To: q.Model}}}})
	case "session.interrupt":
		b.cancel = true
		go b.append(event.Entry{Item: event.Item{ID: "interrupted", Body: event.Notice{Level: "info", Code: api.NoticeTurnInterrupted, Text: "interrupted"}}})
	case "approval.list":
		pending := b.pendingLocked()
		copyResult(out, api.ListApprovalsResult{Approvals: pending})
	case "approval.authenticate":
		if b.authErr != nil {
			return b.authErr
		}
		copyResult(out, api.AuthenticateResult{Token: b.token})
	case "approval.decide":
		d := p.(api.DecideParams)
		b.decisions = append(b.decisions, d)
		if b.decideErr != nil {
			return b.decideErr
		}
		b.decision <- struct{}{}
		copyResult(out, api.SeqResult{Seq: uint64(len(b.entries) + 1)})
	default:
		return errors.New("unexpected method: " + method)
	}
	return nil
}
func (b *fakeBackend) pendingLocked() []api.PendingApproval {
	var pending []api.PendingApproval
	for _, e := range b.entries {
		if r, ok := e.Item.Body.(event.ApprovalRequest); ok {
			pending = append(pending, api.PendingApproval{SessionID: "s", Request: r})
		}
		if d, ok := e.Item.Body.(event.ApprovalDecision); ok {
			for i, p := range pending {
				if p.Request.ApprovalID == d.ApprovalID {
					pending = append(pending[:i], pending[i+1:]...)
					break
				}
			}
		}
	}
	return pending
}
func (b *fakeBackend) Subscribe(_ context.Context, _ event.SessionID, from uint64) (Stream, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.starts = append(b.starts, from)
	var pending []event.ApprovalRequest
	for _, p := range b.pendingLocked() {
		pending = append(pending, p.Request)
	}
	return &fakeStream{b: b, next: from, snap: api.SubscribeResult{SessionState: api.SessionState{Session: b.meta(), HeadSeq: uint64(len(b.entries)), PendingApprovals: pending}}}, nil
}

type fakeStream struct {
	b    *fakeBackend
	next uint64
	snap api.SubscribeResult
}

func (s *fakeStream) Snapshot() api.SubscribeResult { return s.snap }
func (s *fakeStream) Close()                        {}
func (s *fakeStream) Next(ctx context.Context) (event.Entry, error) {
	for {
		s.b.mu.Lock()
		if s.b.gapAt > 0 && !s.b.gapUsed && s.next > s.b.gapAt {
			s.b.gapUsed = true
			s.b.mu.Unlock()
			return event.Entry{}, io.EOF
		}
		if s.next <= uint64(len(s.b.entries)) {
			e := s.b.entries[s.next-1]
			s.next++
			s.b.mu.Unlock()
			return e, nil
		}
		changed := s.b.changed
		s.b.mu.Unlock()
		select {
		case <-ctx.Done():
			return event.Entry{}, ctx.Err()
		case <-changed:
		}
	}
}

type client struct {
	t          *testing.T
	in         *io.PipeWriter
	output     chan json.RawMessage
	done       chan error
	transcript []json.RawMessage
}

func start(t *testing.T, b Backend) *client {
	t.Helper()
	in, send := io.Pipe()
	recv, out := io.Pipe()
	c := &client{t: t, in: send, output: make(chan json.RawMessage, 100), done: make(chan error, 1)}
	s := &Server{Backend: b, Version: "test"}
	go func() { c.done <- s.Serve(context.Background(), in, out); _ = out.Close() }()
	go func() {
		scan := bufio.NewScanner(recv)
		for scan.Scan() {
			c.output <- append([]byte(nil), scan.Bytes()...)
		}
		close(c.output)
	}()
	t.Cleanup(func() {
		_ = send.Close()
		select {
		case err := <-c.done:
			if err != nil {
				t.Errorf("serve: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("server did not exit")
		}
		_ = recv.Close()
	})
	return c
}
func (c *client) send(s string) {
	c.t.Helper()
	if _, err := io.WriteString(c.in, s+"\n"); err != nil {
		c.t.Fatal(err)
	}
}
func (c *client) next() map[string]any {
	c.t.Helper()
	select {
	case raw := <-c.output:
		if len(raw) == 0 {
			c.t.Fatal("server closed output")
		}
		c.transcript = append(c.transcript, raw)
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			c.t.Fatal(err)
		}
		return m
	case <-time.After(5 * time.Second):
		c.t.Fatal("timed out waiting for ACP message")
		return nil
	}
}
func (c *client) init() {
	c.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{"fs":{"readTextFile":true},"terminal":true}}}`)
	m := c.next()
	if m["error"] != nil {
		c.t.Fatal(m)
	}
}
func (c *client) load(cursor uint64) {
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/load", "params": map[string]any{"sessionId": "s", "cwd": "/project", "mcpServers": []any{}, "_meta": cursorMeta{cursor}}})
	c.send(string(raw))
}
func (c *client) prompt() {
	c.send(`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"s","prompt":[{"type":"text","text":"Fix the greeting."}]}}`)
}
func fixture(t *testing.T) []event.Entry {
	t.Helper()
	raw, err := os.ReadFile("testdata/native.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var entries []event.Entry
	scan := bufio.NewScanner(bytes.NewReader(raw))
	for scan.Scan() {
		var e event.Entry
		if err := json.Unmarshal(scan.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, e)
	}
	return entries
}
func TestGoldenSession(t *testing.T) {
	b := fake(t)
	b.script = fixture(t)
	c := start(t, b)
	c.init()
	c.send(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/project","mcpServers":[]}}`)
	if m := c.next(); m["result"].(map[string]any)["sessionId"] != "s" {
		t.Fatal(m)
	}
	c.prompt()
	for {
		m := c.next()
		if m["method"] == "session/request_permission" {
			id, _ := json.Marshal(m["id"])
			c.send(`{"jsonrpc":"2.0","id":` + string(id) + `,"result":{"outcome":{"outcome":"selected","optionId":"allow_once"}}}`)
		}
		if m["id"] == float64(3) {
			if m["result"].(map[string]any)["stopReason"] != "end_turn" {
				t.Fatal(m)
			}
			break
		}
	}
	var transcript []any
	for _, raw := range c.transcript {
		var v any
		_ = json.Unmarshal(raw, &v)
		transcript = append(transcript, v)
	}
	raw, _ := json.MarshalIndent(transcript, "", "  ")
	raw = append(raw, '\n')
	golden(t, "testdata/session.golden", raw)
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.decisions) != 1 || b.decisions[0].Token != "fake-token" || b.decisions[0].Decision != event.AllowOnce {
		t.Fatal(b.decisions)
	}
}
func golden(t *testing.T, path string, got []byte) {
	t.Helper()
	if os.Getenv("UPDATE_ACP_GOLDEN") == "1" {
		if err := os.WriteFile(path, got, 0644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s differs:\n%s", path, got)
	}
}
func TestInitialize(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version string
		caps    string
		valid   bool
	}{{"v1", "1", `{}`, true}, {"no implicit v2", "1", `{"fs":{},"terminal":true}`, true}, {"v2 fallback", "2", `{"fs":{},"terminal":true}`, true}, {"future fallback", "99", `{}`, true}, {"zero", "0", `{}`, false}, {"missing", "null", `{}`, false}, {"string", `"1"`, `{}`, false}, {"bad capabilities", "2", `true`, false}} {
		t.Run(tc.name, func(t *testing.T) {
			c := start(t, fake(t))
			c.send(`{"jsonrpc":"2.0","id":"init","method":"initialize","params":{"protocolVersion":` + tc.version + `,"clientCapabilities":` + tc.caps + `}}`)
			m := c.next()
			if tc.valid {
				if m["result"].(map[string]any)["protocolVersion"] != float64(1) {
					t.Fatal(m)
				}
			} else if m["error"] == nil {
				t.Fatal(m)
			}
		})
	}
}
func TestMalformedAndUnknown(t *testing.T) {
	c := start(t, fake(t))
	c.init()
	for _, tc := range []struct {
		raw  string
		code float64
	}{{`{`, -32700}, {`[]`, -32600}, {`null`, -32600}, {`{"jsonrpc":"1.0","id":4,"method":"oops"}`, -32600}, {`{"jsonrpc":"2.0","id":{},"method":"oops"}`, -32600}, {`{"jsonrpc":"2.0","id":4,"method":"oops","params":{}}`, -32601}, {`{"jsonrpc":"2.0","id":4,"method":"session/load","params":[]}`, -32602}, {`{"jsonrpc":"2.0","id":4,"method":"session/load","params":{"sessionId":42}}`, -32602}} {
		c.send(tc.raw)
		if m := c.next(); m["error"].(map[string]any)["code"] != tc.code {
			t.Fatal(m)
		}
	}
	c.send(`{"jsonrpc":"2.0","id":9,"method":"session/list","params":{}}`)
	if m := c.next(); m["error"] != nil {
		t.Fatal(m)
	}
}
func TestPermissions(t *testing.T) {
	for _, choice := range []string{"allow_once", "allow_always", "reject_once", "reject_always", "cancelled", "unoffered"} {
		t.Run(choice, func(t *testing.T) {
			b := fake(t)
			b.script = fixture(t)
			for i, e := range b.script {
				if r, ok := e.Item.Body.(event.ApprovalRequest); ok {
					r.Options = []event.ApprovalOption{event.AllowOnce, event.AllowAlways, event.RejectOnce, event.RejectAlways}
					b.script[i].Item.Body = r
				}
			}
			c := start(t, b)
			c.init()
			c.load(0)
			_ = c.next()
			c.prompt()
			for {
				m := c.next()
				if m["method"] != "session/request_permission" {
					continue
				}
				outcome := map[string]string{"outcome": "selected", "optionId": choice}
				if choice == "cancelled" {
					outcome = map[string]string{"outcome": "cancelled"}
				}
				raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m["id"], "result": map[string]any{"outcome": outcome}})
				c.send(string(raw))
				break
			}
			if choice == "unoffered" {
				m := c.next()
				if !strings.Contains(string(mustJSON(m)), "not offered") {
					t.Fatal(m)
				}
			} else {
				for {
					m := c.next()
					if m["id"] == float64(3) {
						break
					}
				}
			}
			b.mu.Lock()
			defer b.mu.Unlock()
			if choice == "unoffered" {
				if len(b.decisions) != 0 {
					t.Fatal(b.decisions)
				}
				return
			}
			want := event.ApprovalOption(choice)
			if choice == "cancelled" {
				want = event.RejectOnce
			}
			if len(b.decisions) != 1 || b.decisions[0].Decision != want || b.decisions[0].Token != "fake-token" {
				t.Fatal(b.decisions)
			}
		})
	}
}
func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }
func TestApprovalTokenRefused(t *testing.T) {
	for _, decision := range []string{"allow_once", "reject_once"} {
		t.Run(decision, func(t *testing.T) {
			b := fake(t)
			b.script = fixture(t)
			b.authErr = &api.Error{RPC: -32000, Message: "this client has no terminal"}
			if decision == "allow_once" {
				b.decideErr = &api.Error{RPC: -32000, Message: "approval token required"}
			}
			c := start(t, b)
			c.init()
			c.load(0)
			_ = c.next()
			c.prompt()
			for {
				m := c.next()
				if m["method"] == "session/request_permission" {
					raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m["id"], "result": map[string]any{"outcome": map[string]string{"outcome": "selected", "optionId": decision}}})
					c.send(string(raw))
					break
				}
			}
			if decision == "allow_once" {
				m := c.next()
				if !strings.Contains(string(mustJSON(m)), "approval token required") || !strings.Contains(string(mustJSON(m)), "no terminal") {
					t.Fatal(m)
				}
			} else {
				for {
					if c.next()["id"] == float64(3) {
						break
					}
				}
			}
			b.mu.Lock()
			defer b.mu.Unlock()
			if len(b.decisions) != 1 || b.decisions[0].Token != "" {
				t.Fatal(b.decisions)
			}
			i := slicesIndex(b.calls, "approval.authenticate")
			j := slicesIndex(b.calls, "approval.decide")
			if i < 0 || j <= i {
				t.Fatal(b.calls)
			}
		})
	}
}
func slicesIndex(a []string, s string) int {
	for i, v := range a {
		if v == s {
			return i
		}
	}
	return -1
}
func TestCancel(t *testing.T) {
	b := fake(t)
	b.script = fixture(t)
	c := start(t, b)
	c.init()
	c.load(0)
	_ = c.next()
	c.prompt()
	for {
		if c.next()["method"] == "session/request_permission" {
			break
		}
	}
	c.send(`{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"s"}}`)
	for {
		m := c.next()
		if m["id"] == float64(3) {
			if m["result"].(map[string]any)["stopReason"] != "cancelled" {
				t.Fatal(m)
			}
			break
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.decisions) != 0 || slicesIndex(b.calls, "session.interrupt") < 0 || slicesIndex(b.calls, "session.cancel") >= 0 {
		t.Fatal(b.calls, b.decisions)
	}
}
func TestReconnectCursor(t *testing.T) {
	b := fake(t)
	for _, e := range fixture(t) {
		if e.Item.Kind() != event.KindApprovalRequest {
			b.append(e)
		}
	}
	b.gapAt = 2
	c := start(t, b)
	c.init()
	c.load(0)
	var updates []map[string]any
	var cursor uint64
	for {
		m := c.next()
		if m["id"] == float64(2) {
			break
		}
		updates = append(updates, m)
		seq := uint64(m["params"].(map[string]any)["_meta"].(map[string]any)["omniCursor"].(float64))
		if seq < cursor {
			t.Fatal("duplicate replay", m)
		}
		cursor = seq
	}
	b.mu.Lock()
	starts := append([]uint64(nil), b.starts...)
	head := uint64(len(b.entries))
	b.mu.Unlock()
	if !reflect.DeepEqual(starts, []uint64{1, 3}) {
		t.Fatal(starts)
	}
	c2 := start(t, b)
	c2.init()
	c2.load(head)
	if m := c2.next(); m["id"] != float64(2) {
		t.Fatal("replayed an old update", m)
	}
	b.append(event.Entry{Item: event.Item{ID: "new", Body: event.AssistantMessage{Content: []event.Part{{Type: "text", Text: "new"}}}}})
	if m := c2.next(); !strings.Contains(string(mustJSON(m)), `"text":"new"`) {
		t.Fatal(m)
	}
	if len(updates) == 0 {
		t.Fatal("no replay")
	}
}
func TestWrappedReadOnly(t *testing.T) {
	for _, kind := range []event.SessionKind{"wrapped:claude", "wrapped:codex", "future-kind"} {
		t.Run(string(kind), func(t *testing.T) {
			b := fake(t)
			b.kind = kind
			for _, e := range fixture(t) {
				b.append(e)
			}
			c := start(t, b)
			c.init()
			c.load(0)
			visible := false
			for {
				m := c.next()
				if m["method"] == "session/request_permission" {
					t.Fatal("wrapped permission", m)
				}
				if m["method"] == "session/update" {
					visible = true
				}
				if m["id"] == float64(2) {
					break
				}
			}
			if !visible {
				t.Fatal("wrapped log hidden")
			}
			c.prompt()
			if m := c.next(); m["error"] == nil {
				t.Fatal(m)
			}
			c.send(`{"jsonrpc":"2.0","id":4,"method":"session/cancel","params":{"sessionId":"s"}}`)
			if m := c.next(); m["error"] == nil {
				t.Fatal(m)
			}
			c.send(`{"jsonrpc":"2.0","id":6,"method":"session/set_config_option","params":{"sessionId":"s","configId":"model","value":"claude-b"}}`)
			if m := c.next(); m["error"] == nil {
				t.Fatal(m)
			}
			c.send(`{"jsonrpc":"2.0","id":5,"method":"session/list","params":{}}`)
			if m := c.next(); len(m["result"].(map[string]any)["sessions"].([]any)) != 1 {
				t.Fatal(m)
			}
			b.mu.Lock()
			defer b.mu.Unlock()
			for _, method := range []string{"session.submit", "session.interrupt", "approval.decide", "approval.authenticate", "session.setModel"} {
				if slicesIndex(b.calls, method) >= 0 {
					t.Fatal(b.calls)
				}
			}
		})
	}
}
func TestStopReasons(t *testing.T) {
	for _, reason := range []string{"max_tokens", "max_turn_requests", "refusal"} {
		got, err := stopReason("turn_completed", "the response stopped early: "+reason)
		if err != nil || got != reason {
			t.Fatal(got, err)
		}
	}
	if _, err := stopReason("turn_failed", ""); err == nil {
		t.Fatal("failed turn claimed success")
	}
	if _, err := stopReason("turn_completed", "unknown provider limit"); err == nil {
		t.Fatal("guessed a stop reason")
	}
}
func TestStrictInput(t *testing.T) {
	c := start(t, fake(t))
	c.init()
	for _, raw := range []string{
		`{"jsonrpc":"2.0","id":8,"method":"session/new","params":{"cwd":"relative"}}`,
		`{"jsonrpc":"2.0","id":8,"method":"session/new","params":{"cwd":"/project","mcpServers":[{"name":"untrusted","command":"bad"}]}}`,
		`{"jsonrpc":"2.0","id":8,"method":"session/load","params":{"sessionId":"s","_meta":{"omniCursor":99}}}`,
	} {
		c.send(raw)
		if m := c.next(); m["error"] == nil {
			t.Fatal(m)
		}
	}
	c.load(0)
	_ = c.next()
	c.send(`{"jsonrpc":"2.0","id":8,"method":"session/prompt","params":{"sessionId":"s","prompt":[{"type":"image"}]}}`)
	if m := c.next(); m["error"] == nil {
		t.Fatal(m)
	}
}

func TestOversizedMessageRecovery(t *testing.T) {
	c := start(t, fake(t))
	c.init()
	c.send(strings.Repeat("x", maxMessageBytes+1))
	if m := c.next(); m["error"].(map[string]any)["code"] != float64(-32700) {
		t.Fatal(m)
	}
	c.send(`{"jsonrpc":"2.0","id":4,"method":"session/list","params":{}}`)
	if m := c.next(); m["error"] != nil {
		t.Fatal(m)
	}
}

func TestEmptyPlanClearsAndUnknownToolEnums(t *testing.T) {
	b := fake(t)
	b.append(event.Entry{Item: event.Item{ID: "plan", Body: event.Todo{Steps: []event.TodoStep{}}}})
	b.append(event.Entry{Item: event.Item{ID: "tool", Body: event.ToolCall{ToolCallID: "t", Title: "uncertain", ToolKind: "future", Status: event.ToolUnknown}}})
	c := start(t, b)
	c.init()
	c.load(0)
	plan := c.next()["params"].(map[string]any)["update"].(map[string]any)
	if entries, ok := plan["entries"].([]any); !ok || len(entries) != 0 {
		t.Fatal(plan)
	}
	tool := c.next()["params"].(map[string]any)["update"].(map[string]any)
	if tool["sessionUpdate"] != "tool_call" || tool["status"] != "failed" || tool["kind"] != "other" {
		t.Fatal(tool)
	}
	_ = c.next()
}

func TestStructuredQuestionOnlyOffersRejection(t *testing.T) {
	b := fake(t)
	b.append(event.Entry{Item: event.Item{ID: "ask", Body: event.ApprovalRequest{ApprovalID: "ask", Title: "Your name?", Subject: event.Subject{Type: "ask", ResponseSchema: json.RawMessage(`{"type":"object"}`)}, Options: []event.ApprovalOption{event.AllowOnce, event.RejectOnce}}}})
	c := start(t, b)
	c.init()
	c.load(0)
	for {
		m := c.next()
		if m["method"] != "session/request_permission" {
			continue
		}
		p := m["params"].(map[string]any)
		opts := p["options"].([]any)
		if len(opts) != 1 || opts[0].(map[string]any)["kind"] != "reject_once" || !strings.Contains(p["toolCall"].(map[string]any)["title"].(string), "--response") {
			t.Fatal(m)
		}
		break
	}
}

func TestPendingPermissionAfterCursor(t *testing.T) {
	b := fake(t)
	for _, e := range fixture(t) {
		b.append(e)
		if e.Item.Kind() == event.KindApprovalRequest {
			break
		}
	}
	b.mu.Lock()
	head := uint64(len(b.entries))
	b.mu.Unlock()
	c := start(t, b)
	c.init()
	c.load(head)
	loaded, permission := false, false
	for !loaded || !permission {
		m := c.next()
		if m["id"] == float64(2) {
			loaded = true
			continue
		}
		if m["method"] != "session/request_permission" {
			t.Fatal("replayed consumed content", m)
		}
		permission = true
		raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m["id"], "result": map[string]any{"outcome": map[string]string{"outcome": "cancelled"}}})
		c.send(string(raw))
	}
	select {
	case <-b.decision:
	case <-time.After(5 * time.Second):
		t.Fatal("reconnected permission was not answered")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.decisions) != 1 || b.decisions[0].Decision != event.RejectOnce {
		t.Fatal(b.decisions)
	}
}

func TestPromptAlreadyRunningTurn(t *testing.T) {
	b := fake(t)
	b.script = []event.Entry{
		{Item: event.Item{ID: "user", Body: event.UserMessage{Source: event.SourceHuman, Content: []event.Part{{Type: "text", Text: "new prompt"}}}}},
		{Item: event.Item{ID: "oldreply", Body: event.AssistantMessage{Content: []event.Part{{Type: "text", Text: "answer to old prompt"}}}}},
		{Item: event.Item{ID: "oldend", Body: event.Notice{Level: "info", Code: api.NoticeTurnCompleted, Text: "old turn ended"}}},
		{Item: event.Item{ID: "model", Body: event.ModelOutput{Family: "mock", Items: []json.RawMessage{}}}},
		{Item: event.Item{ID: "reply", Body: event.AssistantMessage{Content: []event.Part{{Type: "text", Text: "answer to new prompt"}}}}},
		{Item: event.Item{ID: "end", Body: event.Notice{Level: "info", Code: api.NoticeTurnCompleted, Text: "new turn ended"}}},
	}
	c := start(t, b)
	c.init()
	c.load(0)
	_ = c.next()
	c.prompt()
	sawNew := false
	for {
		m := c.next()
		if strings.Contains(string(mustJSON(m)), "answer to new prompt") {
			sawNew = true
		}
		if m["id"] == float64(3) {
			if !sawNew {
				t.Fatal("answered with an old turn", m)
			}
			break
		}
	}
}

func TestCleanApprovalWithoutToken(t *testing.T) {
	b := fake(t)
	b.script = fixture(t)
	b.authErr = &api.Error{RPC: -32000, Message: "this client has no terminal", Data: api.ErrorData{Code: api.CodeNotPermitted}}
	c := start(t, b)
	c.init()
	c.load(0)
	_ = c.next()
	c.prompt()
	for {
		m := c.next()
		if m["method"] == "session/request_permission" {
			raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m["id"], "result": map[string]any{"outcome": map[string]string{"outcome": "selected", "optionId": "allow_once"}}})
			c.send(string(raw))
		}
		if m["id"] == float64(3) {
			if m["error"] != nil {
				t.Fatal(m)
			}
			break
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.decisions) != 1 || b.decisions[0].Token != "" || b.decisions[0].Decision != event.AllowOnce {
		t.Fatal(b.decisions)
	}
}

func TestMultipartCursorCommitsAfterLastChunk(t *testing.T) {
	b := fake(t)
	b.append(event.Entry{Item: event.Item{ID: "multi", Body: event.AssistantMessage{Content: []event.Part{{Type: "text", Text: "first"}, {Type: "text", Text: "second"}}}}})
	c := start(t, b)
	c.init()
	c.load(0)
	first := c.next()["params"].(map[string]any)
	if first["_meta"] != nil {
		t.Fatal("partial entry checkpointed", first)
	}
	last := c.next()["params"].(map[string]any)
	if last["_meta"].(map[string]any)["omniCursor"] != float64(1) {
		t.Fatal(last)
	}
	_ = c.next()
	c2 := start(t, b)
	c2.init()
	c2.load(1)
	if m := c2.next(); m["id"] != float64(2) {
		t.Fatal("entry replayed after its cursor", m)
	}
}

func modelOptionOf(t *testing.T, opts any) map[string]any {
	t.Helper()
	list, ok := opts.([]any)
	if !ok || len(list) != 1 {
		t.Fatalf("configOptions %v", opts)
	}
	o := list[0].(map[string]any)
	if o["id"] != "model" || o["category"] != "model" || o["type"] != "select" {
		t.Fatalf("option %v", o)
	}
	return o
}

func TestSetModelFromTheEditor(t *testing.T) {
	b := fake(t)
	c := start(t, b)
	c.init()
	c.send(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/project","mcpServers":[]}}`)
	if o := modelOptionOf(t, c.next()["result"].(map[string]any)["configOptions"]); o["currentValue"] != "claude-a" {
		t.Fatal(o)
	}
	c.send(`{"jsonrpc":"2.0","id":3,"method":"session/set_config_option","params":{"sessionId":"s","configId":"effort","value":"high"}}`)
	if m := c.next(); m["error"] == nil {
		t.Fatal(m)
	}
	c.send(`{"jsonrpc":"2.0","id":4,"method":"session/set_config_option","params":{"sessionId":"s","configId":"model","value":"claude-banned"}}`)
	if m := c.next(); m["error"] == nil {
		t.Fatal(m)
	}
	c.send(`{"jsonrpc":"2.0","id":5,"method":"session/set_config_option","params":{"sessionId":"s","configId":"model","value":"claude-b"}}`)
	gotResult, gotUpdate := false, false
	for !gotResult || !gotUpdate {
		m := c.next()
		switch {
		case m["id"] == float64(5):
			if o := modelOptionOf(t, m["result"].(map[string]any)["configOptions"]); o["currentValue"] != "claude-b" {
				t.Fatal(o)
			}
			gotResult = true
		case m["method"] == "session/update":
			u := m["params"].(map[string]any)["update"].(map[string]any)
			if u["sessionUpdate"] != "config_option_update" {
				t.Fatal(u)
			}
			if o := modelOptionOf(t, u["configOptions"]); o["currentValue"] != "claude-b" {
				t.Fatal(o)
			}
			gotUpdate = true
		default:
			t.Fatal(m)
		}
	}
}

func TestModelOptionGroupsProvidersAndKeepsTheCurrent(t *testing.T) {
	menu := api.SessionModelsResult{Current: "old", Switchable: true,
		Models:    []api.ModelInfo{{Model: "z", Provider: "zz"}, {Model: "a", Provider: "p1"}, {Model: "b", Provider: "p2"}, {Model: "y", Provider: "yy"}},
		Providers: []api.ModelProvider{{Name: "p1", Label: "One"}, {Name: "p2"}}}
	for range 20 { // the order never depends on a map's
		o := modelOption(menu)
		groups, ok := o.Options.([]SelectGroup)
		if !ok {
			t.Fatalf("%+v", o.Options)
		}
		var names []string
		for _, g := range groups {
			names = append(names, g.Name)
		}
		if strings.Join(names, ",") != "This session's model,One,p2,zz,yy" {
			t.Fatalf("groups %v", names)
		}
		if groups[0].Options[0].Value != "old" || len(groups[0].Options) != 1 {
			t.Fatalf("the current model isn't on its own: %+v", groups[0])
		}
	}
	// One provider and the current among its models: a flat list.
	flat := modelOption(api.SessionModelsResult{Current: "a", Models: []api.ModelInfo{{Model: "a", Provider: "p1"}}, Providers: []api.ModelProvider{{Name: "p1"}}})
	if opts, ok := flat.Options.([]SelectOption); !ok || len(opts) != 1 {
		t.Fatalf("%+v", flat.Options)
	}
}

// A load that worked isn't failed, or left half-done, by a menu the daemon can't give.
func TestALoadSurvivesAMenuThatCantBeRead(t *testing.T) {
	b := fake(t)
	b.modelsErr = errors.New("daemon busy")
	c := start(t, b)
	c.init()
	c.send(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/project","mcpServers":[]}}`)
	m := c.next()
	r, ok := m["result"].(map[string]any)
	if !ok || r["sessionId"] != "s" {
		t.Fatal(m)
	}
	if opts, _ := r["configOptions"].([]any); len(opts) != 0 {
		t.Fatalf("options %v", r["configOptions"])
	}
}

// A switch the menu can't be read for afterwards doesn't stop the session's updates.
func TestASwitchWhoseMenuFailsKeepsFollowing(t *testing.T) {
	b := fake(t)
	c := start(t, b)
	c.init()
	c.send(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/project","mcpServers":[]}}`)
	c.next()
	b.mu.Lock()
	b.modelsErr = errors.New("daemon busy")
	b.mu.Unlock()
	b.append(event.Entry{Item: event.Item{ID: "sw", Body: event.Notice{Level: "info", Code: event.NoticeModelSwitched, Text: "t", Switch: &event.ModelSwitch{From: "a", To: "b"}}}})
	b.append(event.Entry{Item: event.Item{ID: "msg", Body: event.AssistantMessage{Content: []event.Part{{Type: event.PartText, Text: "still here"}}}}})
	for {
		m := c.next()
		if u, ok := m["params"].(map[string]any)["update"].(map[string]any); ok && u["sessionUpdate"] == "agent_message_chunk" {
			return
		}
	}
}
