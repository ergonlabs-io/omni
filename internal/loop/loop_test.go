package loop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/ergonlabs-io/omni/internal/checkpoint"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/mcp"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/memory"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/proxy/routing"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/trash"
)

const (
	testTimeout = 60 * time.Second // only bounds a hang
	testModel   = "claude-test"
	sessionID   = event.SessionID("ses_test")
)

// A response is written out the way each API streams it, so these tests go
// through the real adapters.

func frame(typ, data string) string {
	return "event: " + typ + "\ndata: " + data + "\n\n"
}

type part struct {
	text       string
	id, name   string
	input      string
	unfinished bool // the stream dies here
}

func text(s string) part { return part{text: s} }

func call(id, name, input string) part { return part{id: id, name: name, input: input} }

// anthropicStream is a whole response, or as much of one as parts say.
func anthropicStream(parts ...part) []byte {
	var b strings.Builder
	b.WriteString(frame("message_start", `{"type":"message_start","message":{"id":"m","model":"claude-test","usage":{"input_tokens":5,"output_tokens":1}}}`))
	stop := "end_turn"
	for i, p := range parts {
		if p.name != "" {
			stop = "tool_use"
			b.WriteString(frame("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":"tool_use","id":%q,"name":%q,"input":{}}}`, i, p.id, p.name)))
			b.WriteString(frame("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":{"type":"input_json_delta","partial_json":%q}}`, i, p.input)))
		} else {
			b.WriteString(frame("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":"text","text":""}}`, i)))
			b.WriteString(frame("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":{"type":"text_delta","text":%q}}`, i, p.text)))
		}
		if p.unfinished {
			return []byte(b.String())
		}
		b.WriteString(frame("content_block_stop", fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, i)))
	}
	b.WriteString(frame("message_delta", fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q},"usage":{"output_tokens":9}}`, stop)))
	b.WriteString(frame("message_stop", `{"type":"message_stop"}`))
	return []byte(b.String())
}

func openaiStream(parts ...part) []byte {
	var b strings.Builder
	b.WriteString(frame("response.created", `{"type":"response.created","response":{"id":"r","model":"gpt-test"}}`))
	var items []string
	for i, p := range parts {
		var item string
		if p.name != "" {
			item = fmt.Sprintf(`{"type":"function_call","id":"fc%d","call_id":%q,"name":%q,"arguments":%q}`, i, p.id, p.name, p.input)
		} else {
			item = fmt.Sprintf(`{"type":"message","id":"msg%d","role":"assistant","content":[{"type":"output_text","text":%q}]}`, i, p.text)
			b.WriteString(frame("response.output_text.delta", fmt.Sprintf(`{"type":"response.output_text.delta","output_index":%d,"delta":%q}`, i, p.text)))
		}
		items = append(items, item)
		b.WriteString(frame("response.output_item.done", fmt.Sprintf(`{"type":"response.output_item.done","output_index":%d,"item":%s}`, i, item)))
	}
	b.WriteString(frame("response.completed", `{"type":"response.completed","response":{"id":"r","status":"completed","output":[`+strings.Join(items, ",")+`],"usage":{"input_tokens":50,"output_tokens":9}}}`))
	return []byte(b.String())
}

func serve(response []byte) replaybackend.Exchange {
	return replaybackend.Exchange{
		Header:   http.Header{"Content-Type": {"text/event-stream"}},
		Response: response,
	}
}

func reply(parts ...part) replaybackend.Exchange { return serve(anthropicStream(parts...)) }

// bench is one session over a real log, against a scripted model.
type bench struct {
	t         *testing.T
	wake      string // with parent: the child runs in the background
	root      string
	workspace string
	store     sessionlog.Store
	log       sessionlog.Log
	lease     sessionlog.Lease
	backend   *replaybackend.Backend
	url       string
	family    string
	model     string
	limits    Limits
	running   *Session // the one start ran last
	posted    uint64   // the seq of the last entry logMessage appended
	effort    string
	thinking  *bool
	subagent  string
	route     func(routing.Segment, string) (routing.Decision, bool, []error)
	imageRoot string
	nest      Nest
	onDelta   func(event.Delta)
	wrapLog   func(Log) Log
	gate      bool // its sessions have a gate, as the daemon's do
	bin       *trash.Trash
	account   *capacity.Account
	limit     int  // the account's
	parent    bool // its session has a parent
	mcpAuth   mcp.Auth
	// firstParty is omni's own servers the session has, the browser among them.
	firstParty *firstparty.Launcher
	mcpLimits  func() (map[string]config.MCPLimit, error)
	secrets    *tools.Secrets
	sandbox    tools.Sandbox // nil is tools.Unconfined
	memory     func(context.Context, int) (memory.Block, error)

	checkpoints *checkpoint.Store
	documents   DocumentGuard
}

func newBench(t *testing.T, script ...replaybackend.Exchange) *bench {
	t.Helper()
	return benchOn(t, replaybackend.Script(script...))
}

func benchOn(t *testing.T, backend *replaybackend.Backend) *bench {
	t.Helper()
	dir := t.TempDir()
	workspace, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := &bench{
		t:         t,
		root:      filepath.Join(dir, "sessions"),
		workspace: workspace,
		backend:   backend,
		family:    provider.FamilyAnthropic,
		model:     testModel,
		limits:    Limits{Backoff: time.Millisecond, MaxBackoff: 2 * time.Millisecond, Grace: 2 * time.Second, IdleTimeout: time.Hour},
		limit:     capacity.DefaultMaxInflight,
	}
	b.account = capacity.New(capacity.Options{Spread: time.Millisecond}).Account("test", b.limit)
	b.store = sessionlog.NewStore(b.root)
	srv := httptest.NewServer(b.backend)
	t.Cleanup(srv.Close)
	b.url = srv.URL
	b.log, b.lease, err = b.store.Create(context.Background(), b.meta())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		b.log.Close()
		b.lease.Release()
	})
	return b
}

func (b *bench) meta() event.SessionMeta {
	m := event.SessionMeta{
		ID:          sessionID,
		Kind:        "native",
		Model:       b.model,
		Folders:     []event.Folder{{Path: b.workspace, Access: event.AccessRW}},
		CreatedAtMs: 1,
	}
	if b.parent {
		m.Parent = &event.ParentRef{Session: "ses_parent", Wake: b.wake}
	}
	return m
}

func (b *bench) provider() provider.Provider {
	b.t.Helper()
	var p provider.Provider
	var err error
	if b.family == provider.FamilyOpenAI {
		p, err = provider.NewOpenAI(provider.Options{BaseURL: b.url})
	} else {
		p, err = provider.NewAnthropic(provider.Options{BaseURL: b.url})
	}
	if err != nil {
		b.t.Fatal(err)
	}
	return p
}

func (b *bench) session() *Session {
	b.t.Helper()
	dir, err := sessionlog.Dir(b.root, sessionID)
	if err != nil {
		b.t.Fatal(err)
	}
	requests := sessionlog.OpenRequests(dir)
	b.t.Cleanup(func() { requests.Close() })
	var log Log = b.log
	if b.wrapLog != nil {
		log = b.wrapLog(log)
	}
	var gate tools.Gate
	if b.gate {
		gate = Gate{Log: log}
	}
	var sb tools.Sandbox = tools.Unconfined{}
	if b.sandbox != nil {
		sb = b.sandbox
	}
	s, err := New(Config{
		Meta:       b.meta(),
		Log:        log,
		Lease:      b.lease,
		Provider:   b.provider(),
		Capacity:   b.account,
		Requests:   requests,
		Sandbox:    sb,
		ImageRoot:  b.imageRoot,
		Gate:       gate,
		Limits:     b.limits,
		Deltas:     b.onDelta,
		MCPAuth:    b.mcpAuth,
		FirstParty: b.firstParty,
		MCPLimits:  b.mcpLimits,
		Secrets:    b.secrets,
		Memory:     b.memory,

		ReasoningEffort: b.effort,
		Thinking:        b.thinking,
		SubagentModel:   b.subagent,
		Route:           b.route,
		Nest:            b.nest,
		Checkpoints:     b.checkpoints,
		Trash:           b.bin,
		DocGuard:        b.documents,
		Now:             func() time.Time { return time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		b.t.Fatal(err)
	}
	return s
}

// start runs a session until the returned function is called, which waits for it.
func (b *bench) start(s *Session) (stop func() error) {
	b.t.Helper()
	b.running = s
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	return func() error {
		b.t.Helper()
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(testTimeout):
			b.t.Fatal("session did not stop")
			return nil
		}
	}
}

func (b *bench) say(s string) {
	b.t.Helper()
	item := event.Item{
		ID:      event.ItemID("user:" + randomID()),
		Version: event.Version,
		Body:    event.UserMessage{Content: []event.Part{{Type: event.PartText, Text: s}}, Source: event.SourceHuman},
	}
	if _, err := b.log.Append(context.Background(), b.lease.Epoch(), item); err != nil {
		b.t.Fatal(err)
	}
}

func (b *bench) command(code string, turn event.TurnID) {
	b.t.Helper()
	item := event.Item{ID: event.ItemID("cmd:" + randomID()), Version: event.Version, TurnID: turn, Body: event.Notice{Level: "info", Code: code, Text: code}}
	if _, err := b.log.Append(context.Background(), b.lease.Epoch(), item); err != nil {
		b.t.Fatal(err)
	}
}

func (b *bench) entries() []event.Entry {
	b.t.Helper()
	entries, err := b.log.Read(context.Background(), 0, 0)
	if err != nil {
		b.t.Fatal(err)
	}
	return entries
}

// waitFor polls the log until cond holds, which the log's own subscribers can't
// do any faster, and without one a failure here would hang rather than fail.
func (b *bench) waitFor(what string, cond func([]event.Entry) bool) {
	b.t.Helper()
	if !poll(testTimeout, func() bool { return cond(b.entries()) }) {
		b.t.Fatalf("timed out waiting for %s; log:\n%s", what, dump(b.entries()))
	}
}

// poll calls cond until it holds, or limit passes, and says which. It is the last
// resort, for what nothing signals: a file appearing, a process going. Anything the
// session itself does has an event to wait on instead.
func poll(limit time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(limit)
	for {
		if cond() {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(2 * time.Millisecond) // sleep: the interval of a deadline-bounded poll
	}
}

// reacquire takes the session's lease again after Release. Release closes the lock's
// descriptor before it returns, but a flock goes only when every copy of that open
// file is closed, and a command another test is starting in the meantime holds one
// until its exec, which on a busy machine is long enough to be seen: the lock is then
// still held for a moment, and Acquire says so. That moment is the only thing waited
// out. Any other error, or a lease that is never freed, fails the test.
func reacquire(t *testing.T, store sessionlog.Store, id event.SessionID) sessionlog.Lease {
	t.Helper()
	var lease sessionlog.Lease
	var err error
	if !poll(testTimeout, func() bool {
		lease, err = store.Acquire(context.Background(), id)
		return !errors.Is(err, sessionlog.ErrLeaseHeld)
	}) {
		t.Fatalf("the lease stayed held after it was released: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	return lease
}

// waitFollowed returns once the running session has observed everything on the log so
// far, which is when anything a message or command there does at once has been done.
// It is what a "nothing happened" check waits for, in place of a sleep.
func (b *bench) waitFollowed() {
	b.t.Helper()
	entries := b.entries()
	if len(entries) == 0 {
		return
	}
	last := entries[len(entries)-1].Seq
	if !poll(testTimeout, func() bool { return b.running.followed.Load() >= last }) {
		b.t.Fatalf("the session never observed entry %d", last)
	}
}

// cycled returns once s's idle loop has gone round at least once, from the log as it
// is now. Its wake channel holds one token, so each send blocks until the loop has
// taken the one before: when the third goes in, the loop took the second and so
// finished what the first set going. Only for a session that is between turns.
func (b *bench) cycled(s *Session) {
	b.t.Helper()
	timeout := time.After(testTimeout)
	for range 3 {
		select {
		case s.wake <- struct{}{}:
		case <-timeout:
			b.t.Fatal("the session's loop isn't taking wakes")
		}
	}
}

func (b *bench) waitTurns(n int) {
	b.t.Helper()
	b.waitFor(fmt.Sprintf("%d turns", n), func(entries []event.Entry) bool {
		return len(ends(entries)) >= n
	})
}

// complete runs one session until it has finished n turns.
func (b *bench) complete(n int) {
	b.t.Helper()
	stop := b.start(b.session())
	b.waitTurns(n)
	if err := stop(); err != nil {
		b.t.Fatal(err)
	}
	if m := b.backend.Misses(); len(m) > 0 {
		b.t.Fatalf("the model was asked more than the script holds: %v", m)
	}
}

func ends(entries []event.Entry) []string {
	var out []string
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok {
			switch n.Code {
			case NoticeTurnCompleted, NoticeTurnInterrupted, NoticeTurnFailed:
				out = append(out, n.Code)
			}
		}
	}
	return out
}

func dump(entries []event.Entry) string {
	var b strings.Builder
	for _, e := range entries {
		line, _ := json.Marshal(e.Item)
		fmt.Fprintf(&b, "%d %s %s\n", e.Seq, e.TurnID, line)
	}
	return b.String()
}

func notices(entries []event.Entry, code string) []event.Notice {
	var out []event.Notice
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == code {
			out = append(out, n)
		}
	}
	return out
}

// finalCalls is each tool call's latest state, in the order they began.
func finalCalls(entries []event.Entry) []event.ToolCall {
	latest := map[event.ToolCallID]event.ToolCall{}
	var order []event.ToolCallID
	for _, e := range entries {
		if c, ok := e.Item.Body.(event.ToolCall); ok {
			if _, seen := latest[c.ToolCallID]; !seen {
				order = append(order, c.ToolCallID)
			}
			latest[c.ToolCallID] = c
		}
	}
	out := make([]event.ToolCall, len(order))
	for i, id := range order {
		out[i] = latest[id]
	}
	return out
}

func finalCall(t *testing.T, entries []event.Entry, id string) event.ToolCall {
	t.Helper()
	for _, c := range finalCalls(entries) {
		if c.ToolCallID == event.ToolCallID(id) {
			return c
		}
	}
	t.Fatalf("no call %s in:\n%s", id, dump(entries))
	return event.ToolCall{}
}

func (b *bench) file(name, content string) {
	b.t.Helper()
	path := filepath.Join(b.workspace, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		b.t.Fatal(err)
	}
}

func (b *bench) content(name string) string {
	b.t.Helper()
	data, err := os.ReadFile(filepath.Join(b.workspace, name))
	if err != nil {
		b.t.Fatal(err)
	}
	return string(data)
}

func TestMultiToolTask(t *testing.T) {
	t.Parallel()
	cases := []struct {
		family, model string
		stream        func(...part) []byte
		edit          string
		result        string
	}{
		{provider.FamilyAnthropic, "claude-test", anthropicStream, `{"path":"a.txt","old_str":"hello","new_str":"goodbye"}`, `"type":"tool_result"`},
		{provider.FamilyOpenAI, "gpt-test", openaiStream, `{"patch":"*** Begin Patch\n*** Update File: a.txt\n@@\n-hello\n+goodbye\n*** End Patch"}`, `"type":"function_call_output"`},
	}
	for _, c := range cases {
		t.Run(c.family, func(t *testing.T) {
			b := newBench(t,
				serve(c.stream(text("Looking."), call("c1", "read", `{"path":"a.txt"}`), call("c2", "read", `{"path":"b.txt"}`))),
				serve(c.stream(call("c3", "edit", c.edit))),
				serve(c.stream(call("c4", "bash", `{"command":"cat a.txt"}`))),
				serve(c.stream(text("All done."))),
			)
			b.family, b.model = c.family, c.model
			b.file("a.txt", "hello\n")
			b.file("b.txt", "other\n")
			b.say("change hello to goodbye")
			b.complete(1)

			if got := b.content("a.txt"); got != "goodbye\n" {
				t.Fatalf("a.txt is %q", got)
			}
			entries := b.entries()
			for _, call := range finalCalls(entries) {
				if call.Status != event.ToolCompleted {
					t.Fatalf("%s: %s: %s", call.ToolCallID, call.Status, call.RawOutput)
				}
			}
			if got := finalCall(t, entries, "c4").RawOutput; !bytes.Contains(got, []byte("goodbye")) {
				t.Fatalf("bash output %s", got)
			}
			if got := ends(entries); !slices.Equal(got, []string{NoticeTurnCompleted}) {
				t.Fatalf("ended %v", got)
			}

			// Every item of the turn says so, and the human's message doesn't.
			turn := event.TurnID("")
			for _, e := range entries {
				switch e.Item.Body.(type) {
				case event.ToolCall, event.ModelOutput, event.ModelCall, event.AssistantMessage, event.Diff:
					if e.TurnID == "" || (turn != "" && e.TurnID != turn) {
						t.Fatalf("seq %d has turn %q, want %q", e.Seq, e.TurnID, turn)
					}
					turn = e.TurnID
				}
			}

			requests := b.backend.Requests()
			if len(requests) != 4 {
				t.Fatalf("%d requests", len(requests))
			}
			for i, r := range requests {
				if err := project.Validate(c.family, r); err != nil {
					t.Fatalf("request %d: %v", i, err)
				}
			}
			last := string(requests[3])
			if !strings.Contains(last, c.result) || !strings.Contains(last, "goodbye") {
				t.Fatalf("the last request hasn't got the results: %s", last)
			}
			if !strings.Contains(string(requests[0]), "Working directory: "+b.workspace) {
				t.Fatalf("no environment in the first request: %s", requests[0])
			}

			var final []event.AssistantMessage
			for _, e := range entries {
				if m, ok := e.Item.Body.(event.AssistantMessage); ok {
					final = append(final, m)
				}
			}
			if len(final) != 2 || final[0].Phase != event.PhaseCommentary || final[1].Phase != event.PhaseFinalAnswer {
				t.Fatalf("%+v", final)
			}
		})
	}
}

// Every model_call a request made has its request body, and every one on the
// wire is on the log.
func TestModelCallsPointAtTheirBodies(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "read", `{"path":"a"}`)), reply(text("ok")))
	b.file("a", "x\n")
	b.say("go")
	b.complete(1)

	dir, err := sessionlog.Dir(b.root, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	reader := sessionlog.NewRequestReader(dir)
	latest := map[event.ItemID]event.ModelCall{}
	for _, e := range b.entries() {
		if c, ok := e.Item.Body.(event.ModelCall); ok {
			latest[e.Item.ID] = c
		}
	}
	if len(latest) != 2 {
		t.Fatalf("%d model calls", len(latest))
	}
	requests := b.backend.Requests()
	seen := 0
	for _, c := range latest {
		if c.Status != 200 || c.PrefixHash == "" || c.ProjectionVersion == 0 || len(c.PrefixParts) == 0 {
			t.Fatalf("%+v", c)
		}
		body, err := reader.Get(c.BodyRef)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range requests {
			if bytes.Equal(r, body) {
				seen++
			}
		}
	}
	if seen != 2 {
		t.Fatalf("%d of 2 stored bodies are what was sent", seen)
	}
}

func TestInterruptMidStream(t *testing.T) {
	t.Parallel()
	stalled := reply(text("partial answer"))
	stalled.Response = anthropicStream(part{text: "partial answer", unfinished: true})
	stalled.Stall = true
	b := newBench(t, stalled, reply(text("second answer")))
	var once sync.Once
	b.onDelta = func(d event.Delta) {
		if d.Field == "text" && d.Text == "partial answer" {
			once.Do(func() { go b.command(NoticeInterrupt, "") })
		}
	}
	b.say("first")
	s := b.session()
	stop := b.start(s)
	b.waitTurns(1)

	entries := b.entries()
	if got := ends(entries); got[0] != NoticeTurnInterrupted {
		t.Fatalf("ended %v", got)
	}
	var partial []string
	var flags []string
	for _, e := range entries {
		switch body := e.Item.Body.(type) {
		case event.AssistantMessage:
			partial = append(partial, body.Content[0].Text)
		case event.ModelCall:
			flags = body.Flags
		case event.ModelOutput:
			if len(body.Items) != 0 {
				t.Fatalf("an unfinished response reached the model's history: %+v", body)
			}
		}
	}
	if !slices.Equal(partial, []string{"partial answer"}) {
		t.Fatalf("partial output %q", partial)
	}
	if !slices.Equal(flags, []string{"interrupted"}) {
		t.Fatalf("flags %v", flags)
	}

	// The log is consistent: the next turn sends a valid request that leaves the
	// partial text out.
	b.say("second")
	b.waitTurns(2)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	requests := b.backend.Requests()
	last := requests[len(requests)-1]
	if err := project.Validate(provider.FamilyAnthropic, last); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(last, []byte("partial answer")) {
		t.Fatalf("partial output was sent to the model: %s", last)
	}
	if !bytes.Contains(last, []byte("second")) {
		t.Fatalf("no new input: %s", last)
	}
}

func TestInterruptDuringTools(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(
			call("slow", "bash", `{"command":"echo started; sleep 30; touch after-sleep"}`),
			call("next", "bash", `{"command":"touch next-ran"}`),
		),
		reply(text("stopped")),
	)
	b.say("go")
	s := b.session()
	stop := b.start(s)
	b.waitFor("the command to start", func(entries []event.Entry) bool {
		for _, c := range finalCalls(entries) {
			if c.ToolCallID == "slow" && c.Status == event.ToolInProgress {
				return true
			}
		}
		return false
	})
	b.command(NoticeInterrupt, "")
	b.waitTurns(1)

	entries := b.entries()
	if c := finalCall(t, entries, "slow"); c.Status != event.ToolCancelled {
		t.Fatalf("running call ended %s", c.Status)
	}
	if c := finalCall(t, entries, "next"); c.Status != event.ToolCancelled || !bytes.Contains(c.RawOutput, []byte("not run")) {
		t.Fatalf("queued call: %+v", c)
	}
	if _, err := os.Stat(filepath.Join(b.workspace, "next-ran")); err == nil {
		t.Fatal("a queued call ran after the interrupt")
	}
	if len(b.backend.Requests()) != 1 {
		t.Fatal("an interrupted turn went on to call the model")
	}

	b.say("what happened?")
	b.waitTurns(2)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	requests := b.backend.Requests()
	if err := project.Validate(provider.FamilyAnthropic, requests[len(requests)-1]); err != nil {
		t.Fatal(err)
	}
}

// A tool that ignores its context can't hold up an interrupt, and what it says
// after being given up on changes nothing.
func TestToolThatWontStopIsAbandoned(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("stuck", "stuck", `{}`)), reply(text("ok")))
	b.limits.Grace = 10 * time.Millisecond
	release := make(chan struct{})
	finished := make(chan struct{})
	tool := fakeTool{name: "stuck", effect: tools.Mutating, run: func(ctx context.Context, call tools.Call, env tools.Env) (tools.Result, error) {
		defer close(finished)
		return tools.Report(call, env, tools.CallInfo{Kind: event.ToolKindOther, Title: "stuck"}, func() (tools.Result, error) {
			<-release
			return tools.Result{Output: json.RawMessage(`{"late":true}`)}, nil
		})
	}}
	b.say("go")
	s := b.session()
	if err := s.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	stop := b.startWith(s, tool)
	b.waitFor("the call to start", func(entries []event.Entry) bool {
		for _, c := range finalCalls(entries) {
			if c.Status == event.ToolInProgress {
				return true
			}
		}
		return false
	})
	b.command(NoticeInterrupt, "")
	b.waitTurns(1)
	close(release)
	<-finished
	if c := finalCall(t, b.entries(), "stuck"); c.Status != event.ToolUnknown {
		t.Fatalf("%+v", c)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

// What a tool given up on reports later is dropped, so none of it shows up in the
// turn that comes next, but for what stays true whoever listens: a background task.
func TestLateReportsOfAnAbandonedCallAreDropped(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("stuck", "stuck", `{}`)), reply(text("ok")), reply(text("second")))
	b.limits.Grace = 10 * time.Millisecond
	release := make(chan struct{})
	finished := make(chan error, 1)
	tool := fakeTool{name: "stuck", effect: tools.Mutating, run: func(ctx context.Context, call tools.Call, env tools.Env) (tools.Result, error) {
		_, err := tools.Report(call, env, tools.CallInfo{Kind: event.ToolKindOther, Title: "stuck"}, func() (tools.Result, error) {
			<-release
			if err := env.Sink.Emit(event.Item{ID: "stuck-diff", Version: event.Version, Body: event.Diff{}}); err != nil {
				return tools.Result{}, err
			}
			if err := env.Sink.Emit(event.Item{ID: "todo:stuck", Version: event.Version, Body: event.Todo{Steps: []event.TodoStep{{Text: "late", Status: "pending"}}}}); err != nil {
				return tools.Result{}, err
			}
			task := event.Task{TaskID: "task-stuck", TaskKind: "bash", State: event.TaskRunning}
			if err := env.Sink.Emit(event.Item{ID: "task:task-stuck", Version: event.Version, Body: task}); err != nil {
				return tools.Result{}, err
			}
			return tools.Result{Output: json.RawMessage(`{"late":true}`)}, nil
		})
		finished <- err
		return tools.Result{}, err
	}}
	b.say("go")
	s := b.session()
	if err := s.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	stop := b.startWith(s, tool)
	b.waitFor("the call to start", func(entries []event.Entry) bool {
		return len(finalCalls(entries)) == 1 && finalCalls(entries)[0].Status == event.ToolInProgress
	})
	b.command(NoticeInterrupt, "")
	b.waitTurns(1)

	// The next turn is under way when the tool finally reports.
	b.say("again")
	b.waitTurns(2)
	close(release)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	entries := b.entries()
	if c := finalCall(t, entries, "stuck"); c.Status != event.ToolUnknown {
		t.Fatalf("%+v", c)
	}
	var task bool
	for _, e := range entries {
		switch e.Item.Body.(type) {
		case event.Diff, event.Todo:
			if e.Item.ID == "stuck-diff" || e.Item.ID == "todo:stuck" {
				t.Errorf("a late report reached the log: %s %+v", e.Item.ID, e.Item.Body)
			}
		case event.Task:
			task = true
		}
	}
	if !task {
		t.Errorf("the background task's state was dropped:\n%s", dump(entries))
	}
}

// fakeTool lets a test decide what a call does.
type fakeTool struct {
	name   string
	effect tools.Effect
	run    func(context.Context, tools.Call, tools.Env) (tools.Result, error)
}

func (f fakeTool) Name() string { return f.name }
func (f fakeTool) Render(string) tools.ToolSpec {
	return tools.ToolSpec{Name: f.name, InputSchema: json.RawMessage(`{"type":"object"}`)}
}
func (f fakeTool) Classify(json.RawMessage) tools.Effect { return f.effect }
func (f fakeTool) Run(ctx context.Context, call tools.Call, env tools.Env) (tools.Result, error) {
	return f.run(ctx, call, env)
}

// startWith runs a session with tools of the test's own.
func (b *bench) startWith(s *Session, extra ...tools.Tool) (stop func() error) {
	b.t.Helper()
	s.extra = extra
	var rules strings.Builder
	for _, tool := range extra {
		fmt.Fprintf(&rules, "tool %s * allow\n", tool.Name())
	}
	s.cfg.Policy = policyOf(b.t, rules.String())
	return b.start(s)
}

func TestToolCallIsDurableBeforeItRuns(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "spy", `{}`)), reply(text("ok")))
	var status event.ToolStatus
	spy := fakeTool{name: "spy", effect: tools.Mutating, run: func(_ context.Context, call tools.Call, env tools.Env) (tools.Result, error) {
		// Read the files as a crash would leave them, not through the log.
		entries, err := b.store.Peek(context.Background(), sessionID, 0)
		if err != nil {
			return tools.Result{}, err
		}
		status = finalCall(t, entries, "c1").Status
		return tools.Report(call, env, tools.CallInfo{}, func() (tools.Result, error) {
			return tools.Result{Output: json.RawMessage(`{}`)}, nil
		})
	}}
	b.say("go")
	stop := b.startWith(b.session(), spy)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if status != event.ToolPending {
		t.Fatalf("the log said %q when the tool ran", status)
	}
}

// failingLog refuses the items it is told to, as a full disk would.
type failingLog struct {
	Log
	refuse func(event.Item) bool
}

func (f failingLog) Append(ctx context.Context, epoch uint64, item event.Item) (event.Entry, error) {
	if f.refuse(item) {
		return event.Entry{}, errors.New("disk full")
	}
	return f.Log.Append(ctx, epoch, item)
}

func TestToolDoesNotRunIfItsCallCantBeLogged(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "bash", `{"command":"touch ran"}`)))
	b.wrapLog = func(l Log) Log {
		return failingLog{l, func(item event.Item) bool {
			c, ok := item.Body.(event.ToolCall)
			return ok && c.Status == event.ToolPending
		}}
	}
	b.say("go")
	s := b.session()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	err := s.Run(ctx)
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("Run returned %v", err)
	}
	if _, err := os.Stat(filepath.Join(b.workspace, "ran")); err == nil {
		t.Fatal("ran with no record of it")
	}
}

// syncSpy records what is on the log when a body is made durable.
type syncSpy struct {
	RequestStore
	b      *bench
	before []int
}

func (s *syncSpy) Sync(ref event.BlobRef) error {
	n := 0
	for _, e := range s.b.entries() {
		if c, ok := e.Item.Body.(event.ModelCall); ok && c.BodyRef == ref {
			n++
		}
	}
	s.before = append(s.before, n)
	return s.RequestStore.Sync(ref)
}

func TestRequestBodyIsDurableBeforeItsModelCall(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("ok")))
	b.say("go")
	s := b.session()
	spy := &syncSpy{RequestStore: s.cfg.Requests, b: b}
	s.cfg.Requests = spy
	stop := b.start(s)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(spy.before, []int{0}) {
		t.Fatalf("model_calls naming the body at each sync: %v", spy.before)
	}
}

func TestLostLeaseStopsBeforeRunning(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "bash", `{"command":"touch ran"}`)))
	b.say("go")
	s := b.session()
	s.cfg.Lease = staleLease{b.lease}
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if err := s.Run(ctx); !errors.Is(err, sessionlog.ErrStaleEpoch) {
		t.Fatalf("Run returned %v", err)
	}
	if _, err := os.Stat(filepath.Join(b.workspace, "ran")); err == nil {
		t.Fatal("ran without the lease")
	}
}

type staleLease struct{ sessionlog.Lease }

func (staleLease) Renew() error { return &sessionlog.StaleEpochError{Epoch: 1, Current: 2} }

func TestRetriesNeverDuplicateAToolCall(t *testing.T) {
	t.Parallel()
	cut := anthropicStream(text("I'll append."), part{id: "c1", name: "bash", input: `{"command":"echo x >> count"}`, unfinished: true})
	overloaded := replaybackend.Exchange{
		Status:   529,
		Header:   http.Header{"Content-Type": {"application/json"}},
		Response: []byte(`{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`),
	}
	b := newBench(t,
		serve(cut),
		overloaded,
		reply(call("c1", "bash", `{"command":"echo x >> count"}`)),
		serve(cut),
		reply(text("done")),
	)
	b.say("append once")
	b.complete(1)

	if got := b.content("count"); got != "x\n" {
		t.Fatalf("the command ran %d times", strings.Count(got, "x"))
	}
	entries := b.entries()
	attempts := map[event.ItemID]bool{}
	var failed int
	for _, e := range entries {
		if c, ok := e.Item.Body.(event.ModelCall); ok {
			attempts[e.Item.ID] = true
			if slices.Contains(c.Flags, "failed") {
				failed++
			}
		}
	}
	if len(attempts) != 5 || failed != 3 {
		t.Fatalf("%d attempts on the log, %d failed:\n%s", len(attempts), failed, dump(entries))
	}
	if got := len(notices(entries, NoticeRetry)); got != 3 {
		t.Fatalf("%d retry notices", got)
	}
	if got := len(finalCalls(entries)); got != 1 {
		t.Fatalf("%d calls", got)
	}
	// Nothing but the finished attempt reaches the next request.
	requests := b.backend.Requests()
	if n := bytes.Count(requests[len(requests)-1], []byte(`"tool_use"`)); n != 1 {
		t.Fatalf("%d tool_use blocks", n)
	}
}

func TestErrorThatRetryingCantFixEndsTheTurnNotTheSession(t *testing.T) {
	t.Parallel()
	refused := replaybackend.Exchange{
		Status:   400,
		Header:   http.Header{"Content-Type": {"application/json"}},
		Response: []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"no"}}`),
	}
	b := newBench(t, refused, reply(text("back")))
	b.say("one")
	s := b.session()
	stop := b.start(s)
	b.waitTurns(1)
	if got := len(b.backend.Requests()); got != 1 {
		t.Fatalf("%d attempts", got)
	}
	b.say("two")
	b.waitTurns(2)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if got := ends(b.entries()); !slices.Equal(got, []string{NoticeTurnFailed, NoticeTurnCompleted}) {
		t.Fatalf("ended %v", got)
	}
}

func TestRetriesRunOut(t *testing.T) {
	t.Parallel()
	cut := serve(anthropicStream(part{text: "x", unfinished: true}))
	b := newBench(t, cut, cut, cut)
	b.limits.MaxAttempts = 3
	b.say("go")
	b.complete(1)
	entries := b.entries()
	if got := ends(entries); got[0] != NoticeTurnFailed {
		t.Fatalf("ended %v", got)
	}
	if got := len(b.backend.Requests()); got != 3 {
		t.Fatalf("%d attempts", got)
	}
}

func TestEmptyResponseAfterToolsEndsTheTurn(t *testing.T) {
	t.Parallel()
	empty := serve(anthropicStream())
	b := newBench(t, reply(call("c1", "read", `{"path":"a"}`)), empty, empty)
	b.limits.MaxAttempts = 2
	b.file("a", "x\n")
	b.say("go")
	b.complete(1)
	entries := b.entries()
	if got := ends(entries); got[0] != NoticeTurnCompleted {
		t.Fatalf("ended %v", got)
	}
	// A child that ended like this didn't answer, and its parent hears that.
	if n := notices(entries, NoticeEmptyAnswer); len(n) != 1 {
		t.Errorf("response_empty notices = %d, want 1", len(n))
	}
	if got := Outcome(entries, nil); got.Status != event.ResultNoAnswer {
		t.Errorf("outcome = %+v", got)
	}
}

// An empty response is asked for once more and no further, however many attempts the
// limits allow: the comment on the empty-answer notice says asking again changes
// nothing, and each attempt is billed.
func TestAnEmptyResponseIsRetriedOnce(t *testing.T) {
	t.Parallel()
	empty := serve(anthropicStream())
	b := newBench(t, reply(call("c1", "read", `{"path":"a"}`)), empty, empty, empty, empty, empty)
	b.limits.MaxAttempts = 5
	b.file("a", "x\n")
	b.say("go")
	b.complete(1)
	if got := len(b.backend.Requests()); got != 3 { // the tool call, then two tries at the answer
		t.Fatalf("%d requests, want 3", got)
	}
	if got := ends(b.entries()); got[0] != NoticeTurnCompleted {
		t.Fatalf("ended %v", got)
	}
}

func TestStepLimit(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "read", `{"path":"a"}`)), reply(call("c2", "read", `{"path":"a"}`)))
	b.limits.MaxSteps = 2
	b.file("a", "x\n")
	b.say("go")
	b.complete(1)
	if got := ends(b.entries()); got[0] != NoticeTurnFailed {
		t.Fatalf("ended %v", got)
	}
}

func TestDependenciesAreAlwaysEarlierInTheLog(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "read", `{"path":"a"}`), call("c2", "edit", `{"path":"a","old_str":"x","new_str":"y"}`)), reply(text("ok")))
	b.file("a", "x\n")
	b.say("go")
	b.complete(1)

	// The log is one file written in seq order and an fsync covers everything
	// before it, so order on the log is order of durability. Any prefix of it is
	// something a crash could leave, and none may hold an effect without its cause.
	calls := map[event.ItemID]bool{}
	outputs := map[event.ToolCallID]bool{}
	var filled, modelCall bool
	for _, e := range b.entries() {
		switch body := e.Item.Body.(type) {
		case event.ModelCall:
			modelCall = true
		case event.ModelOutput:
			if len(body.Items) > 0 {
				if !modelCall {
					t.Fatalf("seq %d: a response with no model call", e.Seq)
				}
				filled = true
				for _, raw := range body.Items {
					var block struct {
						ID string `json:"id"`
					}
					if json.Unmarshal(raw, &block) == nil && block.ID != "" {
						outputs[event.ToolCallID(block.ID)] = true
					}
				}
			}
		case event.ToolCall:
			if !filled || !outputs[body.ToolCallID] {
				t.Fatalf("seq %d: call %s before the response asking for it", e.Seq, body.ToolCallID)
			}
			if !calls[e.Item.ID] && body.Status != event.ToolPending {
				t.Fatalf("seq %d: call %s first appears as %s", e.Seq, body.ToolCallID, body.Status)
			}
			calls[e.Item.ID] = true
		case event.Diff:
			if !calls[tools.CallItemID(body.ToolCallID)] {
				t.Fatalf("seq %d: a diff before its call", e.Seq)
			}
		}
	}
}

// crash leaves a log as a process dying partway through a call would: the model
// asked for these, the writer logged the intents, and that's all anyone knows.
func (b *bench) crash(s *Session, calls ...part) {
	b.t.Helper()
	if err := s.Prepare(context.Background()); err != nil {
		b.t.Fatal(err)
	}
	b.say("go")
	add := func(id string, turn event.TurnID, body event.Body) {
		b.t.Helper()
		item := event.Item{ID: event.ItemID(id), Version: event.Version, Body: body, TurnID: turn}
		if _, err := b.log.Append(context.Background(), b.lease.Epoch(), item); err != nil {
			b.t.Fatal(err)
		}
	}
	const turn = event.TurnID("turn_dead")
	add("note:dead", turn, event.Notice{Level: "info", Code: NoticeTurnStarted, Text: "turn started"})
	var output []json.RawMessage
	for _, c := range calls {
		output = append(output, json.RawMessage(fmt.Sprintf(`{"type":"tool_use","id":%q,"name":%q,"input":%s}`, c.id, c.name, c.input)))
	}
	add("out:dead", turn, event.ModelOutput{Family: provider.FamilyAnthropic, Items: output})
	for _, c := range calls {
		add("tool:"+c.id, turn, event.ToolCall{
			ToolCallID: event.ToolCallID(c.id),
			Tool:       c.name,
			ToolKind:   event.ToolKindOther,
			Title:      c.name,
			Status:     event.ToolPending,
			RawInput:   json.RawMessage(c.input),
		})
	}
}

func TestResumeMarksPendingCallsAndNeverRunsThem(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("I'll check what happened.")))
	b.file("a", "x\n")
	s := b.session()
	b.crash(s,
		call("mut", "bash", `{"command":"touch ran"}`),
		call("ed", "edit", `{"path":"a","old_str":"x","new_str":"y"}`),
		call("rd", "read", `{"path":"a"}`),
	)
	if !HasWork(b.entries()) {
		t.Fatal("a dead turn should count as work")
	}

	b.complete(1)

	entries := b.entries()
	if c := finalCall(t, entries, "mut"); c.Status != event.ToolUnknown {
		t.Fatalf("%+v", c)
	}
	if c := finalCall(t, entries, "ed"); c.Status != event.ToolUnknown {
		t.Fatalf("%+v", c)
	}
	if c := finalCall(t, entries, "rd"); c.Status != event.ToolCancelled {
		t.Fatalf("%+v", c)
	}
	if _, err := os.Stat(filepath.Join(b.workspace, "ran")); err == nil {
		t.Fatal("a pending call ran on resume")
	}
	if got := b.content("a"); got != "x\n" {
		t.Fatalf("a pending edit ran on resume: %q", got)
	}
	// The user is told.
	if got := len(notices(entries, NoticeOutcomeUnknown)); got != 2 {
		t.Fatalf("%d notices", got)
	}
	// And so is the model.
	sent := string(b.backend.Requests()[0])
	if strings.Count(sent, "outcome of this tool call is unknown") != 2 {
		t.Fatalf("the model wasn't told: %s", sent)
	}
	if !strings.Contains(sent, `"is_error":true`) {
		t.Fatalf("not an error: %s", sent)
	}
}

func TestResumeOfAClosedSessionDoesNothing(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	s := b.session()
	b.crash(s, call("mut", "bash", `{"command":"touch ran"}`))
	b.command(NoticeCancelled, "")
	if HasWork(b.entries()) {
		t.Fatal("a cancelled session has no work")
	}
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if err := b.session().Run(ctx); err != nil {
		t.Fatal(err)
	}
	if got := len(b.backend.Requests()); got != 0 {
		t.Fatalf("%d requests", got)
	}
}

// A message that lands while a response is being written comes after that response
// in what the model sees, and gets an answer of its own in the same turn.
func TestMessageDuringAResponse(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("first answer")), reply(text("second answer")))
	var once sync.Once
	said := make(chan struct{})
	b.onDelta = func(d event.Delta) {
		once.Do(func() {
			b.say("while you were talking")
			close(said)
		})
	}
	b.say("question")
	b.complete(1)
	<-said

	requests := b.backend.Requests()
	if len(requests) != 2 {
		t.Fatalf("%d requests", len(requests))
	}
	if bytes.Contains(requests[0], []byte("while you were talking")) {
		t.Fatalf("the first request saw the future: %s", requests[0])
	}
	second := string(requests[1])
	answer, late := strings.Index(second, "first answer"), strings.Index(second, "while you were talking")
	if answer < 0 || late < answer {
		t.Fatalf("out of order: %s", second)
	}
	if err := project.Validate(provider.FamilyAnthropic, requests[1]); err != nil {
		t.Fatal(err)
	}
}

func TestMessageDuringToolsWaitsForTheResults(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "bash", `{"command":"true"}`)), reply(text("ok")))
	b.wrapLog = func(l Log) Log {
		return interceptLog{l, func(item event.Item) {
			if c, ok := item.Body.(event.ToolCall); ok && c.Status == event.ToolInProgress {
				b.say("hold on")
			}
		}}
	}
	b.say("go")
	b.complete(1)
	requests := b.backend.Requests()
	second := string(requests[1])
	result, late := strings.Index(second, `"tool_result"`), strings.Index(second, "hold on")
	if result < 0 || late < result {
		t.Fatalf("out of order: %s", second)
	}
	if err := project.Validate(provider.FamilyAnthropic, requests[1]); err != nil {
		t.Fatal(err)
	}
}

type interceptLog struct {
	Log
	before func(event.Item)
}

func (i interceptLog) Append(ctx context.Context, epoch uint64, item event.Item) (event.Entry, error) {
	i.before(item)
	return i.Log.Append(ctx, epoch, item)
}

func TestInterruptForAnotherTurnIsIgnored(t *testing.T) {
	t.Parallel()
	stalled := reply(text("x"))
	stalled.Stall = true
	stalled.Response = anthropicStream(part{text: "x", unfinished: true})
	b := newBench(t, stalled)
	saw := make(chan struct{})
	var once sync.Once
	b.onDelta = func(event.Delta) { once.Do(func() { close(saw) }) }
	b.say("go")
	stop := b.start(b.session())
	<-saw
	// The turn's cancel is watched, as the wrong answer to this is to call it: the
	// turn's end would come later than the log can say.
	var cancelled atomic.Bool
	b.running.mu.Lock()
	cancel := b.running.turn.cancel
	b.running.turn.cancel = func() { cancelled.Store(true); cancel() }
	b.running.mu.Unlock()
	b.command(NoticeInterrupt, "turn_old")
	var turn event.TurnID
	for _, e := range b.entries() {
		if e.TurnID != "" && e.TurnID != "turn_old" {
			turn = e.TurnID
		}
	}
	b.waitFollowed() // an interrupt is acted on as it is observed
	if cancelled.Load() {
		t.Fatal("a stale interrupt cancelled the turn")
	}
	if got := ends(b.entries()); len(got) != 0 {
		t.Fatalf("a stale interrupt ended the turn: %v", got)
	}
	b.command(NoticeInterrupt, turn)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

func TestCancelEndsTheSession(t *testing.T) {
	t.Parallel()
	stalled := reply(text("x"))
	stalled.Stall = true
	stalled.Response = anthropicStream(part{text: "x", unfinished: true})
	b := newBench(t, stalled)
	saw := make(chan struct{})
	var once sync.Once
	b.onDelta = func(event.Delta) { once.Do(func() { close(saw) }) }
	b.say("go")
	s := b.session()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	<-saw
	b.command(NoticeCancelled, "")
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("cancel did not end the session")
	}
	if got := ends(b.entries()); !slices.Equal(got, []string{NoticeTurnInterrupted}) {
		t.Fatalf("ended %v", got)
	}
}

func TestDaemonStoppingLosesBackgroundCommands(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "bash", `{"command":"sleep 60","timeout_ms":20}`)), reply(text("moved")))
	b.say("go")
	stop := b.start(b.session())
	b.waitTurns(1)
	entries := b.entries()
	task := func(entries []event.Entry) event.TaskState {
		var state event.TaskState
		for _, e := range entries {
			if t, ok := e.Item.Body.(event.Task); ok {
				state = t.State
			}
		}
		return state
	}
	if got := task(entries); got != "running" {
		t.Fatalf("task is %q", got)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if got := task(b.entries()); got != event.TaskLost {
		t.Fatalf("task is %q after the daemon stopped", got)
	}
}

func TestIdleSessionEndsUnlessACommandIsRunning(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "bash", `{"command":"sleep 0.3","timeout_ms":10}`)), reply(text("moved")))
	b.limits.IdleTimeout = 30 * time.Millisecond
	b.say("go")
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if err := b.session().Run(ctx); err != nil {
		t.Fatal(err)
	}
	var state event.TaskState
	for _, e := range b.entries() {
		if task, ok := e.Item.Body.(event.Task); ok {
			state = task.State
		}
	}
	if state != "completed" {
		t.Fatalf("the session ended with its command %q", state)
	}
}

func TestPatchSentToTheShellGoesThroughEdit(t *testing.T) {
	t.Parallel()
	cmd, err := json.Marshal(map[string]string{"command": "apply_patch <<'EOF'\n*** Begin Patch\n*** Add File: new.txt\n+hello\n*** End Patch\nEOF"})
	if err != nil {
		t.Fatal(err)
	}
	b := newBench(t, reply(call("c1", "bash", string(cmd))), reply(text("ok")))
	b.say("go")
	b.complete(1)
	if got := b.content("new.txt"); got != "hello\n" {
		t.Fatalf("%q", got)
	}
	if c := finalCall(t, b.entries(), "c1"); c.Tool != "edit" || c.Status != event.ToolCompleted {
		t.Fatalf("%+v", c)
	}
}

func TestCallsTheModelCantUseFailForTheModelToRead(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "imaginary", `{}`)), reply(text("ok")))
	b.say("go")
	b.complete(1)
	c := finalCall(t, b.entries(), "c1")
	if c.Status != event.ToolFailed || !bytes.Contains(c.RawOutput, []byte("no tool called imaginary")) {
		t.Fatalf("%+v", c)
	}
	// It is told what there is, which is usually what it was after.
	want := "The tools are: bash, edit, mcp, message, read, search, spawn, todo. An MCP server's tools are called through mcp"
	if !bytes.Contains(c.RawOutput, []byte(want)) {
		t.Errorf("output = %s, want it to contain %q", c.RawOutput, want)
	}
}

func TestCrashedToolIsAResultNotAnOutage(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "boom", `{}`)), reply(text("ok")))
	boom := fakeTool{name: "boom", effect: tools.ReadOnly, run: func(context.Context, tools.Call, tools.Env) (tools.Result, error) {
		panic("kaboom")
	}}
	b.say("go")
	stop := b.startWith(b.session(), boom)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if c := finalCall(t, b.entries(), "c1"); c.Status != event.ToolFailed || !bytes.Contains(c.RawOutput, []byte("kaboom")) {
		t.Fatalf("%+v", c)
	}
}

func TestReadsRunTogetherAndEverythingElseInOrder(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(
		call("r1", "probe", `{"read":true}`),
		call("r2", "probe", `{"read":true}`),
		call("w1", "probe", `{}`),
		call("r3", "probe", `{"read":true}`),
	), reply(text("ok")))
	var mu sync.Mutex
	var order []string
	both := make(chan struct{})
	var meet sync.Once
	reads := 0
	probe := probeTool{run: func(id string, read bool) {
		mu.Lock()
		order = append(order, id)
		if read && (id == "r1" || id == "r2") {
			reads++
			if reads == 2 {
				meet.Do(func() { close(both) })
			}
		}
		mu.Unlock()
		if id == "r1" || id == "r2" {
			select {
			case <-both: // only reachable if both are in here at once
			case <-time.After(testTimeout):
				t.Error("reads did not run together")
			}
		}
	}}
	b.say("go")
	stop := b.startWith(b.session(), probe)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if len(order) != 4 || order[2] != "w1" || order[3] != "r3" {
		t.Fatalf("order %v", order)
	}
}

type probeTool struct{ run func(id string, read bool) }

func (probeTool) Name() string { return "probe" }
func (probeTool) Render(string) tools.ToolSpec {
	return tools.ToolSpec{Name: "probe", InputSchema: json.RawMessage(`{"type":"object"}`)}
}
func (probeTool) Classify(in json.RawMessage) tools.Effect {
	if bytes.Contains(in, []byte("read")) {
		return tools.ReadOnly
	}
	return tools.Mutating
}
func (p probeTool) Run(_ context.Context, call tools.Call, env tools.Env) (tools.Result, error) {
	return tools.Report(call, env, tools.CallInfo{}, func() (tools.Result, error) {
		p.run(string(call.ID), p.Classify(call.Input) == tools.ReadOnly)
		return tools.Result{Output: json.RawMessage(`{}`)}, nil
	})
}

// The frozen prefix is what every request of every session pays for, so it has a
// hard budget. Nothing here can count tokens exactly, and JSON runs denser than
// prose, so bytes over three stands in for tokens, which overestimates both.
func TestFrozenPrefixFitsTheBudget(t *testing.T) {
	const budget = 2000
	registerTestPrompt(t, "grok-test", "Test budget prompt.")
	for _, p := range modelPrompts {
		name := p.prefix
		if name == "" {
			name = "shared"
		}
		t.Run(name, func(t *testing.T) {
			for _, c := range []struct{ family, model string }{
				{provider.FamilyAnthropic, "claude-test"},
				{provider.FamilyAnthropicVertex, "claude-test"},
				{provider.FamilyOpenAI, "gpt-test"},
				{provider.FamilyOpenAI, "grok-test"}, // hash anchors, the longest edit tool
			} {
				t.Run(c.family+"/"+c.model, func(t *testing.T) {
					b := newBench(t)
					b.family, b.model = c.family, c.model
					s := b.session()
					s.family = c.family
					s.tools = s.build()
					params, err := s.params()
					if err != nil {
						t.Fatal(err)
					}
					if err := s.freeze(context.Background(), p.text(), params, ""); err != nil {
						t.Fatal(err)
					}
					b.say("hi")
					if len(s.tools) != 8 {
						t.Fatalf("%d tools", len(s.tools))
					}
					req, err := project.Project(b.entries(), project.Policy{})
					if err != nil {
						t.Fatal(err)
					}
					names := map[string]bool{}
					var prefix event.ContextPrefix
					for _, e := range b.entries() {
						if p, ok := e.Item.Body.(event.ContextPrefix); ok {
							prefix = p
						}
					}
					for _, tool := range prefix.Tools {
						names[tool.Name] = true
					}
					for _, name := range []string{"read", "edit", "bash", "search", "spawn", "todo", "message", "mcp"} {
						if !names[name] {
							t.Fatalf("%s is not in the prefix", name)
						}
					}
					if tokens := req.PrefixLen / 3; tokens >= budget {
						t.Fatalf("prefix is about %d tokens (%d bytes), over the budget of %d", tokens, req.PrefixLen, budget)
					}
				})
			}
		})
	}
}

func TestPrepareOnlyFreezesOnce(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	for range 3 {
		if err := b.session().Prepare(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	for _, e := range b.entries() {
		if _, ok := e.Item.Body.(event.ContextPrefix); ok {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d prefixes", n)
	}
	if got := len(b.entries()); got != 2 {
		t.Fatalf("%d entries:\n%s", got, dump(b.entries()))
	}
}

// Once a session's model has answered, nothing can move the session to another
// one: not a setting, not a route. The attempt is refused before anything is written
// or sent, and the session is still there, on its model, for the next run.
func TestTheMainThreadNeverSwitchesModel(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		serve(openaiStream(text("one"))),
		serve(openaiStream(text("two"))),
	)
	b.family, b.model = provider.FamilyOpenAI, "gpt-test"
	b.say("go")
	b.complete(1)
	if model, pinned, err := Pinned(context.Background(), b.log); err != nil || !pinned || model != "gpt-test" {
		t.Fatalf("pinned = %q %v %v", model, pinned, err)
	}

	before := len(b.entries())
	b.model = "grok-test"
	if err := b.session().Prepare(context.Background()); !errors.Is(err, ErrModelPinned) {
		t.Fatalf("prepare on another model: %v", err)
	}
	b.say("again")
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if err := b.session().Run(ctx); !errors.Is(err, ErrModelPinned) {
		t.Fatalf("run on another model: %v", err)
	}
	entries := b.entries()
	if len(entries) != before+1 { // only the input said since
		t.Fatalf("the refusal wrote to the log:\n%s", dump(entries[before:]))
	}
	for _, e := range entries {
		if p, ok := e.Item.Body.(event.ContextPrefix); ok && p.Model != "gpt-test" {
			t.Fatalf("a prefix for %s was frozen", p.Model)
		}
	}
	if n := len(b.backend.Requests()); n != 1 {
		t.Fatalf("%d requests reached a model", n)
	}

	// On its own model it goes on as before.
	b.model = "gpt-test"
	b.complete(2)
}

// A session whose model hasn't answered has nothing built on it, so a person who sets
// another model mends it, as before.
func TestAModelThatNeverAnsweredCanBeReplaced(t *testing.T) {
	t.Parallel()
	b := newBench(t, serve(openaiStream(text("one"))))
	b.family, b.model = provider.FamilyOpenAI, "gpt-test"
	if err := b.session().Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, pinned, err := Pinned(context.Background(), b.log); err != nil || pinned {
		t.Fatalf("pinned before an answer: %v %v", pinned, err)
	}
	b.model = "grok-test"
	b.say("go")
	b.complete(1)
	if model, pinned, _ := Pinned(context.Background(), b.log); !pinned || model != "grok-test" {
		t.Fatalf("pinned = %q %v", model, pinned)
	}
}

// A fork may name its own model once; after that model answers, it is pinned too.
func TestAForkIsPinnedToItsOwnModel(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		serve(openaiStream(text("one"))),
		serve(openaiStream(text("two"))),
	)
	b.family, b.model = provider.FamilyOpenAI, "gpt-test"
	b.say("go")
	b.complete(1)
	b.command(NoticeForked, "")
	b.model = "grok-test"
	b.say("again")
	b.complete(2)
	b.model = "gpt-test"
	if err := b.session().Prepare(context.Background()); !errors.Is(err, ErrModelPinned) {
		t.Fatalf("the fork went back to its source's model: %v", err)
	}
}

// A fork copies its source's prefix. The session's own model is the one it was
// told it would get, so the first run writes a prefix for it, tools included.
func TestForkReplacesThePrefixModel(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		serve(openaiStream(text("one"))),
		serve(openaiStream(text("two"))),
	)
	b.family, b.model = provider.FamilyOpenAI, "gpt-test"
	b.say("go")
	b.complete(1)

	// What a fork's copy ends with, as session.fork and a forked child write it.
	b.command(NoticeForked, "")
	b.model = "grok-test"
	for range 2 {
		if err := b.session().Prepare(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	b.say("again")
	b.complete(2)

	entries := b.entries()
	var prefixes []event.ContextPrefix
	var calls []string
	for _, e := range entries {
		switch body := e.Item.Body.(type) {
		case event.ContextPrefix:
			prefixes = append(prefixes, body)
		case event.ModelCall:
			calls = append(calls, body.Model)
		}
	}
	if len(prefixes) != 2 || prefixes[1].Model != "grok-test" || prefixes[1].Reason == "" {
		t.Fatalf("prefixes: %+v", prefixes)
	}
	if prefixes[1].System != prefixes[0].System {
		t.Error("the system prompt changed")
	}
	schema := func(p event.ContextPrefix) string {
		for _, tool := range p.Tools {
			if tool.Name == "edit" {
				return string(tool.InputSchema)
			}
		}
		return ""
	}
	if schema(prefixes[0]) == schema(prefixes[1]) {
		t.Error("the edit tool wasn't rendered for the new model")
	}
	if last := calls[len(calls)-1]; last != "grok-test" {
		t.Fatalf("calls went to %v", calls)
	}
	var notice bool
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == project.NoticeCode {
			notice = strings.Contains(n.Text, "forked to grok-test")
		}
	}
	if !notice {
		t.Fatalf("the change isn't explained:\n%s", dump(entries))
	}
}

func TestHashAnchoredModelReadsAnchors(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		serve(openaiStream(call("c1", "read", `{"path":"a"}`))),
		serve(openaiStream(text("ok"))),
	)
	b.family, b.model = provider.FamilyOpenAI, "grok-test"
	b.file("a", "hello\n")
	b.say("go")
	b.complete(1)
	output := string(finalCall(t, b.entries(), "c1").RawOutput)
	if !strings.Contains(output, "1:") || !strings.Contains(output, "|hello") {
		t.Fatalf("no anchors: %s", output)
	}
}

func TestEditNeedsTheFileToHaveBeenRead(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(call("c1", "edit", `{"path":"a","old_str":"zz","new_str":"y"}`)),
		reply(call("c2", "read", `{"path":"a"}`)),
		reply(call("c3", "edit", `{"path":"a","old_str":"x","new_str":"y"}`)),
		reply(text("ok")),
	)
	b.file("a", "x\n")
	b.say("go")
	b.complete(1)
	entries := b.entries()
	if c := finalCall(t, entries, "c1"); c.Status != event.ToolFailed {
		t.Fatalf("an edit went through unread: %+v", c)
	}
	if c := finalCall(t, entries, "c3"); c.Status != event.ToolCompleted {
		t.Fatalf("%+v", c)
	}
	if got := b.content("a"); got != "y\n" {
		t.Fatalf("%q", got)
	}
}

func TestSpawnWithNowhereToGoTellsTheModel(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "spawn", `{"task":"x"}`)), reply(text("ok")))
	stop := b.start(b.session())
	defer stop()
	b.say("go")
	b.waitTurns(1)
	c := finalCall(t, b.entries(), "c1")
	if c.Status != event.ToolFailed || !strings.Contains(string(c.RawOutput), "not available") {
		t.Fatalf("call = %+v", c)
	}
}

// A session's history is in its API's own shape. A model of another API style, which
// one backend can now serve, can't read it, and the session says so instead of sending it.
func TestASessionRefusesAModelOfAnotherAPIStyle(t *testing.T) {
	t.Parallel()
	b := newBench(t, serve(openaiStream(text("one"))))
	b.family, b.model = provider.FamilyOpenAI, "gpt-test"
	b.say("go")
	b.complete(1)

	b.family, b.model = provider.FamilyAnthropic, "claude-test"
	err := b.session().Prepare(context.Background())
	if err == nil || !strings.Contains(err.Error(), "needs a new session") || !strings.Contains(err.Error(), "openai session") {
		t.Fatalf("got %v", err)
	}
}

// A model call that fails ends the turn in words a person can act on, with what a
// client needs to offer the fix, and the error as it came kept beside it.
func TestARefusedKeyEndsTheTurnInPlainWords(t *testing.T) {
	t.Parallel()
	refused := replaybackend.Exchange{
		Status:   401,
		Header:   http.Header{"Content-Type": {"application/json"}},
		Response: []byte(`{"type":"error","error":{"type":"authentication_error","message":"User not found."}}`),
	}
	b := newBench(t, refused)
	b.say("one")
	b.complete(1)
	failed := notices(b.entries(), NoticeTurnFailed)
	if len(failed) != 1 || failed[0].Failure == nil {
		t.Fatalf("%+v", failed)
	}
	n, f := failed[0], failed[0].Failure
	if strings.Contains(n.Text, "anthropic") || strings.Contains(n.Text, "401") || !strings.Contains(n.Text, "refused your key") {
		t.Errorf("%q", n.Text)
	}
	if f.Why != "bad_key" || f.Fix != "replace_key" || f.Family != "anthropic" || !strings.Contains(f.Detail, "authentication_error") {
		t.Errorf("%+v", f)
	}
}

func TestARateLimitIsSaidWhileOmniTriesAgain(t *testing.T) {
	t.Parallel()
	limited := replaybackend.Exchange{
		Status:   429,
		Header:   http.Header{"Content-Type": {"application/json"}},
		Response: []byte(`{"type":"error","error":{"type":"rate_limit_error","message":"slow"}}`),
	}
	b := newBench(t, limited, reply(text("back")))
	b.say("one")
	b.complete(1)
	retries := notices(b.entries(), NoticeRetry)
	if len(retries) != 1 || retries[0].Failure == nil {
		t.Fatalf("%+v", retries)
	}
	if f := retries[0].Failure; f.Why != "rate_limited" || f.RetryInMs <= 0 || !strings.Contains(retries[0].Text, "omni will try again") {
		t.Errorf("%+v %q", f, retries[0].Text)
	}
}
