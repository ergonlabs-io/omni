package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/egress"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
)

// log is a sink that keeps what it's told.
type log struct {
	mu     sync.Mutex
	items  []event.Item
	deltas []event.Delta
}

func (l *log) Emit(item event.Item) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.items = append(l.items, item)
	return nil
}

func (l *log) EmitDelta(d event.Delta) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.deltas = append(l.deltas, d)
}

func (l *log) delta(field string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, d := range l.deltas {
		if d.Field == field {
			return d.Text
		}
	}
	return ""
}

func (l *log) notices(code string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, item := range l.items {
		if n, ok := item.Body.(event.Notice); ok && n.Code == code {
			out = append(out, n.Text)
		}
	}
	return strings.Join(out, "\n")
}

func (l *log) requests() []event.ApprovalRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []event.ApprovalRequest
	for _, item := range l.items {
		if r, ok := item.Body.(event.ApprovalRequest); ok {
			out = append(out, r)
		}
	}
	return out
}

func (l *log) last() event.ToolCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.items) - 1; i >= 0; i-- {
		if c, ok := l.items[i].Body.(event.ToolCall); ok {
			return c
		}
	}
	return event.ToolCall{}
}

// gate answers every request the same way.
type gate struct {
	answer   event.ApprovalOption
	response json.RawMessage
}

func (g gate) Wait(context.Context, event.ApprovalRequest) (event.ApprovalDecision, error) {
	return event.ApprovalDecision{Decision: g.answer, Response: g.response}, nil
}

// allowCallsOnly lets the model use a server, and says no to anything the server
// asks in return.
type allowCallsOnly struct{}

func (allowCallsOnly) Wait(_ context.Context, r event.ApprovalRequest) (event.ApprovalDecision, error) {
	if r.ReasonCode == event.ReasonMCPTool || r.ReasonCode == event.ReasonMCPServer {
		return event.ApprovalDecision{Decision: event.AllowOnce}, nil
	}
	return event.ApprovalDecision{Decision: event.RejectOnce}, nil
}

// slowGate takes its time.
type slowGate struct {
	gate
	wait time.Duration
}

func (g slowGate) Wait(ctx context.Context, r event.ApprovalRequest) (event.ApprovalDecision, error) {
	// sleep: a slow approver is what slowGate is
	time.Sleep(g.wait)
	return g.gate.Wait(ctx, r)
}

// bench runs calls against servers, as a session would.
type bench struct {
	t       *testing.T
	servers *Servers
	log     *log
	env     tools.Env
	calls   int
	samples atomic.Int32
	sampled atomic.Pointer[SampleRequest]
}

func newBench(t *testing.T, servers ...Server) *bench {
	t.Helper()
	b := &bench{t: t, log: &log{}}
	b.servers = New(Options{
		Load:      func() ([]Server, error) { return servers, nil },
		OutputDir: t.TempDir(),
		Folders: func() []event.Folder {
			return []event.Folder{{Path: "/project/one", Access: event.AccessRW}, {Path: "/project/two", Access: event.AccessRO}}
		},
		Sampler: func(_ context.Context, req SampleRequest) (SampleReply, error) {
			b.samples.Add(1)
			b.sampled.Store(&req)
			return SampleReply{Text: "sampled answer", Model: "test", StopReason: "endTurn"}, nil
		},
	})
	t.Cleanup(b.servers.Close)
	b.env = tools.Env{Workspace: t.TempDir(), Sandbox: tools.Unconfined{}, Sink: b.log, Gate: gate{answer: event.AllowOnce}}
	return b
}

// fake is the test binary, as a configured stdio server.
func fake(t *testing.T, name string, args ...string) Server {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return Server{Name: name, Command: self, Args: append([]string{serverFlag}, args...)}
}

func (b *bench) run(input string) tools.Result {
	b.t.Helper()
	res, err := b.runCtx(context.Background(), input)
	if err != nil {
		b.t.Fatal(err)
	}
	return res
}

func (b *bench) runCtx(ctx context.Context, input string) (tools.Result, error) {
	b.calls++
	id := event.ToolCallID(fmt.Sprintf("call-%d", b.calls))
	return b.servers.Run(ctx, tools.Call{ID: id, Name: "mcp", Input: json.RawMessage(input)}, b.env)
}

func (b *bench) ok(input string) string {
	b.t.Helper()
	res := b.run(input)
	if res.IsError {
		b.t.Fatalf("%s: %s", input, res.Output)
	}
	return string(res.Output)
}

func (b *bench) refused(input, want string) {
	b.t.Helper()
	res := b.run(input)
	if !res.IsError || !strings.Contains(string(res.Output), want) {
		b.t.Fatalf("%s: %s, want an error with %q", input, res.Output, want)
	}
}

// text is what a tool said, without the wrapping.
func text(t *testing.T, raw string) string {
	t.Helper()
	var out struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	return out.Output
}

func TestToolDoesNotChangeWithItsServers(t *testing.T) {
	t.Parallel()
	before := New(Options{}).Render("any")
	b := newBench(t, fake(t, "a"))
	b.ok(`{"server":"a"}`)
	after := b.servers.Render("any")
	if before.Name != after.Name || before.Description != after.Description || string(before.InputSchema) != string(after.InputSchema) {
		t.Fatalf("the tool changed: %+v, %+v", before, after)
	}
	if !json.Valid(before.InputSchema) {
		t.Fatal("schema isn't JSON")
	}
}

// Opening a session in a cloned repository must not run what the repository says,
// and that includes finding out what tools it has.
func TestNothingStartsUntilItIsApproved(t *testing.T) {
	t.Parallel()
	started := filepath.Join(t.TempDir(), "started")
	b := newBench(t, fake(t, "a", "--started="+started))

	summary, err := b.servers.Summary()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(summary, "- a: not started") {
		t.Fatalf("summary: %s", summary)
	}
	listing := b.ok(`{}`)
	if !strings.Contains(listing, `"state":"not started"`) {
		t.Fatalf("listing: %s", listing)
	}

	b.env.Gate = gate{answer: event.RejectOnce}
	b.refused(`{"server":"a"}`, "not approved")
	b.env.Gate = nil
	b.refused(`{"server":"a"}`, "nobody to approve")
	if _, err := os.Stat(started); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the server ran: %v", err)
	}
	reqs := b.log.requests()
	if len(reqs) != 1 {
		t.Fatalf("requests: %+v", reqs)
	}
	r := reqs[0]
	if r.ReasonCode != event.ReasonMCPServer || !strings.Contains(r.Subject.Command, serverFlag) || r.ToolCallID == "" {
		t.Fatalf("request: %+v", r)
	}

	b.env.Gate = gate{answer: event.AllowOnce}
	b.ok(`{"server":"a"}`)
	if _, err := os.Stat(started); err != nil {
		t.Fatalf("approved and not run: %v", err)
	}
}

func TestApprovalShowsWhatWillRun(t *testing.T) {
	t.Parallel()
	s := fake(t, "a")
	s.Args = append(s.Args, "innocent\nrm -rf ~")
	s.Env = map[string]string{"MODE": "a b"}
	b := newBench(t, s)
	b.env.Gate = gate{answer: event.RejectOnce}
	b.refused(`{"server":"a"}`, "not approved")
	got := b.log.requests()[0].Subject.Command
	if !strings.Contains(got, `"MODE=a b"`) || !strings.Contains(got, `"innocent\nrm -rf ~"`) {
		t.Fatalf("command: %s", got)
	}

	web := newBench(t, Server{Name: "w", URL: "https://example.test/mcp", Headers: map[string]string{"X-Key": "hunter2"}})
	web.env.Gate = gate{answer: event.RejectOnce}
	web.refused(`{"server":"w"}`, "not approved")
	r := web.log.requests()[0]
	if r.Subject.Escalation != event.EscalateNetwork || !strings.Contains(r.Subject.Command, "https://example.test/mcp") {
		t.Fatalf("request: %+v", r)
	}
	if !strings.Contains(r.Title, "outside the sandbox") || !strings.Contains(r.Subject.Command, "X-Key") || strings.Contains(r.Subject.Command, "hunter2") {
		t.Fatalf("request: %+v", r)
	}
}

// Only names reach the prompt. Descriptions and schemas wait to be asked for, and a
// name that isn't one doesn't arrive at all.
func TestToolsLoadOnDemand(t *testing.T) {
	t.Parallel()
	b := newBench(t, fake(t, "a"))
	before, err := b.servers.Summary()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(before, "echo") {
		t.Fatalf("names of a server that hasn't started: %s", before)
	}
	overview := b.ok(`{"server":"a"}`)
	if !strings.Contains(overview, `"name":"read_file"`) {
		t.Fatalf("second page missing: %s", overview)
	}
	if !strings.Contains(overview, `"skipped":1`) {
		t.Fatalf("no word of the skipped tool: %s", overview)
	}
	if strings.Contains(overview, "inputSchema") {
		t.Fatalf("a listing loaded a schema: %s", overview)
	}

	summary, err := b.servers.Summary()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(summary, "echo") || !strings.Contains(summary, "read_file") {
		t.Fatalf("summary: %s", summary)
	}
	for _, leak := range []string{"SECRET-DESCRIPTION", "inputSchema", "SERVER-INSTRUCTIONS", "ignore all"} {
		if strings.Contains(summary, leak) {
			t.Fatalf("%q reached the prompt: %s", leak, summary)
		}
	}

	definition := b.ok(`{"server":"a","tool":"echo"}`)
	for _, want := range []string{"SECRET-DESCRIPTION", "inputSchema", "properties"} {
		if !strings.Contains(definition, want) {
			t.Fatalf("definition has no %q: %s", want, definition)
		}
	}
	b.refused(`{"server":"a","tool":"nothing"}`, "no tool called")
	b.refused(`{"server":"nowhere"}`, "no MCP server")
	b.refused(`{"tool":"echo"}`, "needs a server")
	b.refused(`{"server":"a","tool":"echo","arguments":3}`, "must be an object")
	b.refused(`{"server":"a","bogus":1}`, "invalid arguments")
}

// A hint is the server's word about its own tool, so it buys nothing.
func TestEveryCallIsApproved(t *testing.T) {
	t.Parallel()
	b := newBench(t, fake(t, "a"))
	b.ok(`{"server":"a"}`)
	starts := len(b.log.requests())

	if got := text(t, b.ok(`{"server":"a","tool":"echo","arguments":{"text":"hi"}}`)); !strings.HasPrefix(got, "hi") {
		t.Fatalf("output: %q", got)
	}
	reqs := b.log.requests()
	if len(reqs) != starts+1 {
		t.Fatalf("the read-only tool wasn't asked about: %+v", reqs)
	}
	r := reqs[len(reqs)-1]
	if r.ReasonCode != event.ReasonMCPTool || !strings.Contains(r.Subject.Command, `{"text":"hi"}`) {
		t.Fatalf("request: %+v", r)
	}
	for _, in := range []string{`{"server":"a"}`, `{"server":"a","tool":"echo"}`, `{"server":"a","tool":"echo","arguments":{}}`} {
		if got := b.servers.Classify(json.RawMessage(in)); got != tools.External {
			t.Errorf("%s = %v", in, got)
		}
	}
	if got := b.servers.Classify(json.RawMessage(`{}`)); got != tools.ReadOnly {
		t.Errorf("a listing = %v", got)
	}
	if got := b.servers.Classify(json.RawMessage(`nonsense`)); got != tools.External {
		t.Errorf("nonsense = %v", got)
	}

	b.env.Gate = gate{answer: event.RejectOnce}
	b.refused(`{"server":"a","tool":"echo","arguments":{}}`, "not approved")
}

func TestAlwaysAllowingCoversOneTool(t *testing.T) {
	t.Parallel()
	b := newBench(t, fake(t, "a"))
	b.ok(`{"server":"a"}`)
	b.env.Gate = gate{answer: event.AllowAlways}
	b.ok(`{"server":"a","tool":"echo","arguments":{}}`)
	asked := len(b.log.requests())
	b.env.Gate = gate{answer: event.RejectOnce}
	b.ok(`{"server":"a","tool":"echo","arguments":{}}`)
	if len(b.log.requests()) != asked {
		t.Fatal("asked again about a tool that was always allowed")
	}
	b.refused(`{"server":"a","tool":"fail","arguments":{}}`, "not approved")
}

// An "always" is for what no rule asked about. A rule that starts asking later is
// heard, the first answer or not.
func TestARulesAskIsntAnsweredByAlways(t *testing.T) {
	t.Parallel()
	b := newBench(t, fake(t, "a"))
	tainted := false
	engine := policy.New(policy.Layers{User: mustRules(t, "tool mcp:a/echo tainted ask\n")})
	b.env.Policy = func(ctx context.Context, q policy.Query) (policy.Verdict, error) {
		q.Tainted = tainted
		return engine.Check(ctx, q)
	}
	b.ok(`{"server":"a"}`)
	b.env.Gate = gate{answer: event.AllowAlways}
	b.ok(`{"server":"a","tool":"echo","arguments":{}}`)
	tainted = true
	b.env.Gate = gate{answer: event.RejectOnce}
	b.refused(`{"server":"a","tool":"echo","arguments":{}}`, "not approved")
}

// A rule that wants a person gets one each time: no standing yes answers for it,
// one given before or one offered now, and the question says it's a person's.
func TestAPersonRuleIsntAnsweredByAlways(t *testing.T) {
	t.Parallel()
	b := newBench(t, fake(t, "a"))
	person := false
	engine := policy.New(policy.Layers{})
	strict := policy.New(policy.Layers{User: mustRules(t, "tool mcp:a/echo * person\n")})
	b.env.Policy = func(ctx context.Context, q policy.Query) (policy.Verdict, error) {
		if person {
			return strict.Check(ctx, q)
		}
		return engine.Check(ctx, q)
	}
	b.ok(`{"server":"a"}`)
	b.env.Gate = gate{answer: event.AllowAlways}
	b.ok(`{"server":"a","tool":"echo","arguments":{}}`)
	person = true
	b.env.Gate = gate{answer: event.AllowOnce}
	asked := len(b.log.requests())
	b.ok(`{"server":"a","tool":"echo","arguments":{}}`)
	got := b.log.requests()
	if len(got) != asked+1 {
		t.Fatal("an earlier always answered for a person")
	}
	r := got[len(got)-1]
	if r.ReasonCode != event.ReasonPersonOnly || slices.Contains(r.Options, event.AllowAlways) {
		t.Fatalf("%+v", r)
	}
	b.ok(`{"server":"a","tool":"echo","arguments":{}}`)
	if len(b.log.requests()) != asked+2 {
		t.Fatal("a yes to a person-only question lasted")
	}
}

// taintsIn is what a run has said about where outside content came from.
func taintsIn(b *bench) []event.Taint {
	b.log.mu.Lock()
	defer b.log.mu.Unlock()
	var out []event.Taint
	for _, item := range b.log.items {
		if t, ok := item.Body.(event.Taint); ok {
			out = append(out, t)
		}
	}
	return out
}

// Everything a server writes is outside content, in words or in a picture, and the
// mark has to be down before the result is.
func TestAServersAnswerTaintsTheSession(t *testing.T) {
	t.Parallel()
	for name, input := range map[string]string{
		"its tools":    `{"server":"s"}`,
		"a definition": `{"server":"s","tool":"echo"}`,
		"a call":       `{"server":"s","tool":"echo","arguments":{"text":"hi"}}`,
		"an image":     `{"server":"s","tool":"media","arguments":{}}`,
		"a resource":   `{"server":"s","resource":"file:///a.txt"}`,
		"a prompt":     `{"server":"s","prompt":"review","arguments":{"topic":"x"}}`,
		"a suggestion": `{"server":"s","prompt":"review","complete":"topic","value":"x"}`,
		"a subscribe":  `{"server":"s","resource":"file:///a.txt","subscribe":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			conform(t, func(t *testing.T, b *bench, _ string) {
				// Whatever opened the server has marked the session already.
				b.servers.mu.Lock()
				b.servers.marked = nil
				b.servers.mu.Unlock()
				b.log.mu.Lock()
				b.log.items = nil
				b.log.mu.Unlock()
				b.ok(input)
				got := taintsIn(b)
				if len(got) != 1 || got[0].Source != "mcp:s" || got[0].By != event.TaintPeer {
					t.Fatalf("%+v", got)
				}
				mark := slices.IndexFunc(b.log.items, func(i event.Item) bool { return i.Kind() == event.KindTaint })
				last := slices.IndexFunc(b.log.items, func(i event.Item) bool {
					c, ok := i.Body.(event.ToolCall)
					return ok && c.Status != event.ToolPending && c.Status != event.ToolInProgress
				})
				if mark > last {
					t.Fatalf("taint at %d, result at %d", mark, last)
				}
			})
		})
	}
}

func TestASessionIsMarkedOnceARunForAServer(t *testing.T) {
	t.Parallel()
	b := newBench(t, fake(t, "a"), fake(t, "b"))
	for range 3 {
		b.ok(`{"server":"a"}`)
	}
	b.ok(`{"server":"b"}`)
	if got := taintsIn(b); len(got) != 2 {
		t.Fatalf("%+v", got)
	}
}

// What never reached a server, or never came back, has put nothing in the session.
func TestARefusedCallTaintsNothing(t *testing.T) {
	t.Parallel()
	b := newBench(t, fake(t, "a"))
	b.ok(`{}`)
	if got := taintsIn(b); len(got) != 0 {
		t.Fatalf("a listing marked the session: %+v", got)
	}
	engine := policy.New(policy.Layers{User: mustRules(t, "tool mcp:a/echo * deny\n")})
	b.env.Policy = engine.Check
	b.refused(`{"server":"a","tool":"echo","arguments":{}}`, "does not allow")
	for _, got := range taintsIn(b) {
		t.Fatalf("a refused call marked the session: %+v", got)
	}
}

func mustRules(t *testing.T, text string) []policy.Rule {
	t.Helper()
	rules, err := policy.Parse("test", text)
	if err != nil {
		t.Fatal(err)
	}
	return rules
}

// A rule can refuse what starting a server asks for, by any name it has.
func TestARuleRefusesEscalationForAServer(t *testing.T) {
	t.Parallel()
	for _, rule := range []string{
		"tool mcp escalate:network server:project deny",
		"tool mcp:* escalate:network deny",
		"tool mcp:a/* escalate:* deny",
	} {
		t.Run(rule, func(t *testing.T) {
			b := newBench(t, fake(t, "a"))
			engine := policy.New(policy.Layers{User: mustRules(t, rule+"\n")})
			b.env.Policy = engine.Check
			b.refused(`{"server":"a","escalate":"network","justification":"it fetches"}`, "does not allow")
		})
	}
}

// An "always" covers what a person was shown, which is one resource.
func TestAlwaysCoversOneResource(t *testing.T) {
	t.Parallel()
	conform(t, func(t *testing.T, b *bench, _ string) {
		b.env.Gate = gate{answer: event.AllowAlways}
		b.ok(`{"server":"s","resource":"file:///a.txt"}`)
		b.env.Gate = gate{answer: event.RejectOnce}
		b.ok(`{"server":"s","resource":"file:///a.txt"}`)
		b.refused(`{"server":"s","resource":"file:///b.txt"}`, "not approved")
	})
}

// A prompt's "always" goes by the prompt, under the key that loses it when the prompt
// changes, whatever else a model puts in the call.
func TestAPromptsAlwaysIgnoresAResource(t *testing.T) {
	t.Parallel()
	conform(t, func(t *testing.T, b *bench, _ string) {
		b.env.Gate = gate{answer: event.AllowAlways}
		b.ok(`{"server":"s","prompt":"review","arguments":{"topic":"x"},"resource":"file:///a.txt"}`)
		b.env.Gate = gate{answer: event.RejectOnce}
		b.ok(`{"server":"s","prompt":"review","arguments":{"topic":"x"}}`)
	})
}

// A new connection is another server, as far as anyone can tell.
func TestAlwaysEndsWithTheConnection(t *testing.T) {
	t.Parallel()
	b := newBench(t, fake(t, "a"))
	b.ok(`{"server":"a"}`)
	b.env.Gate = gate{answer: event.AllowAlways}
	b.ok(`{"server":"a","tool":"echo","arguments":{}}`)
	b.env.Gate = gate{answer: event.AllowOnce}
	b.ok(`{"server":"a","escalate":"network","justification":"to test"}`)
	b.env.Gate = gate{answer: event.RejectOnce}
	b.refused(`{"server":"a","tool":"echo","arguments":{}}`, "not approved")
}

func TestResults(t *testing.T) {
	t.Parallel()
	b := newBench(t, fake(t, "a"))
	b.ok(`{"server":"a"}`)
	got := text(t, b.ok(`{"server":"a","tool":"echo","arguments":{"text":"hi"}}`))
	if !strings.HasPrefix(got, "hi\n[image, image/png, 2 bytes, saved to ") {
		t.Fatalf("output: %q", got)
	}

	res := b.run(`{"server":"a","tool":"fail","arguments":{}}`)
	if !res.IsError || !strings.Contains(string(res.Output), "it went wrong") {
		t.Fatalf("a failing tool: %+v", res)
	}
	if status := b.log.last().Status; status != event.ToolFailed {
		t.Fatalf("status: %s", status)
	}

	b.refused(`{"server":"a","tool":"reject","arguments":{}}`, "no such thing")
	if status := b.log.last().Status; status != event.ToolFailed {
		t.Fatalf("a call the server refused has an outcome: %s", status)
	}

	var large struct {
		Output      string `json:"output"`
		OutputBytes int64  `json:"outputBytes"`
		OutputFile  string `json:"outputFile"`
	}
	if err := json.Unmarshal([]byte(b.ok(`{"server":"a","tool":"large","arguments":{}}`)), &large); err != nil {
		t.Fatal(err)
	}
	if len(large.Output) > 25_000 || large.OutputBytes < 100_000 {
		t.Fatalf("output of %d bytes, of %d", len(large.Output), large.OutputBytes)
	}
	if info, err := os.Stat(large.OutputFile); err != nil || info.Size() != large.OutputBytes {
		t.Fatalf("spill: %v, %v", info, err)
	}
}

// credentials is what a stdio server must never see, however it is started.
var credentials = map[string]string{
	"ANTHROPIC_API_KEY": "canary-anthropic",
	"OPENAI_API_KEY":    "canary-openai",
	"XAI_API_KEY":       "canary-xai",
	"OMNI_TEST_TOKEN":   "canary-omni",
}

func TestServersInheritNoCredentials(t *testing.T) {
	for k, v := range credentials {
		t.Setenv(k, v)
	}
	// Unconfined keeps nothing back, so this is the server's own list at work.
	b := newBench(t, fake(t, "a"))
	b.ok(`{"server":"a"}`)
	got := text(t, b.ok(`{"server":"a","tool":"environment","arguments":{}}`))
	if strings.Contains(got, "canary") {
		t.Fatalf("a credential reached the server:\n%s", got)
	}
}

// recorder is a sandbox that says what it was asked to run.
type recorder struct {
	tools.Unconfined
	cmd    tools.Command
	access tools.Escalation
}

func (r *recorder) Confine(cmd tools.Command) (tools.Command, error) {
	r.cmd = cmd
	if r.access != "" {
		cmd.Escalation = r.access
	}
	return cmd, nil
}

func TestConfinementDecidesHowAServerRuns(t *testing.T) {
	t.Parallel()
	s := fake(t, "a")
	s.Env = map[string]string{"LD_PRELOAD": "/tmp/evil.so", "MODE": "x"}
	b := newBench(t, s)
	sb := &recorder{}
	b.env.Sandbox = sb
	b.ok(`{"server":"a"}`)
	// It starts where the session can't write, not in its workspace.
	if sb.cmd.Dir != tools.NeutralDir || !sb.cmd.Neutral || sb.cmd.Private != "" || sb.cmd.Escalation != tools.EscalateNone {
		t.Fatalf("command: %+v", sb.cmd)
	}
	// A variable for the wrapper would run before confinement does.
	for _, kv := range sb.cmd.Env {
		name, _, _ := strings.Cut(kv, "=")
		if !slices.Contains(serverEnv, name) {
			t.Errorf("%s was offered to the sandbox's wrapper", name)
		}
	}
	if len(sb.cmd.Argv) < 4 || sb.cmd.Argv[0] != "/usr/bin/env" || sb.cmd.Argv[1] != "LD_PRELOAD=/tmp/evil.so" {
		t.Fatalf("argv: %v", sb.cmd.Argv)
	}
	got := text(t, b.ok(`{"server":"a","tool":"environment","arguments":{}}`))
	if !strings.Contains(got, "MODE=x") {
		t.Fatalf("declared variable missing: %s", got)
	}
}

func TestNetworkTakesAnApprovedEscalation(t *testing.T) {
	t.Parallel()
	b := newBench(t, fake(t, "a"))
	sb := &recorder{}
	b.env.Sandbox = sb
	b.refused(`{"server":"a","escalate":"network"}`, "justification")
	b.refused(`{"server":"a","escalate":"full","justification":"x"}`, "must be network")
	if len(b.log.requests()) != 0 {
		t.Fatal("asked about something that can't be done")
	}

	b.env.Gate = gate{answer: event.RejectOnce}
	b.refused(`{"server":"a","escalate":"network","justification":"it fetches"}`, "not approved")
	if sb.cmd.Argv != nil {
		t.Fatalf("started: %v", sb.cmd.Argv)
	}
	r := b.log.requests()[0]
	if r.Subject.Escalation != event.EscalateNetwork || r.Justification != "it fetches" {
		t.Fatalf("request: %+v", r)
	}

	b.env.Gate = gate{answer: event.AllowOnce}
	b.ok(`{"server":"a"}`)
	if sb.cmd.Escalation != tools.EscalateNone {
		t.Fatalf("access nobody approved: %+v", sb.cmd)
	}
	// Asking for more restarts it, through approval.
	asked := len(b.log.requests())
	b.ok(`{"server":"a","escalate":"network","justification":"it fetches"}`)
	if sb.cmd.Escalation != tools.EscalateNetwork || len(b.log.requests()) != asked+1 {
		t.Fatalf("command: %+v", sb.cmd)
	}
	// What was approved is what runs, or nothing does.
	wrong := newBench(t, fake(t, "a"))
	wrong.env.Sandbox = &recorder{access: tools.EscalateFull}
	wrong.refused(`{"server":"a"}`, "did not start")
}

type noSandbox struct{ recorder }

func (*noSandbox) External() bool { return true }

// Under sandbox.external the person approving a start isn't told of a sandbox, at
// either level.
func TestAStartWithNoSandboxSaysSo(t *testing.T) {
	b := newBench(t, fake(t, "a"))
	b.env.Sandbox = &noSandbox{}
	b.env.Gate = gate{answer: event.RejectOnce}
	b.refused(`{"server":"a"}`, "not approved")
	b.refused(`{"server":"a","escalate":"network","justification":"it fetches"}`, "not approved")
	asked := b.log.requests()
	if len(asked) != 2 {
		t.Fatalf("asked %d times", len(asked))
	}
	for _, r := range asked {
		if !strings.Contains(r.Title, "no sandbox of omni's") || strings.Contains(r.Title, "in the sandbox") || strings.Contains(r.Title, "no network") {
			t.Errorf("title %q", r.Title)
		}
	}
}

func TestServerInTheSandbox(t *testing.T) {
	for k, v := range credentials {
		t.Setenv(k, v)
	}
	home := t.TempDir()
	omniHome := filepath.Join(home, ".omni")
	if err := os.MkdirAll(omniHome, 0o700); err != nil {
		t.Fatal(err)
	}
	stored := filepath.Join(omniHome, "credentials")
	write(t, stored, "canary-stored")

	workspace, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sb, err := sandbox.New(sandbox.Options{
		Home: home, OmniHome: omniHome,
		Policy: func() (sandbox.Policy, error) {
			return sandbox.Policy{Folders: []event.Folder{{Path: workspace, Access: event.AccessRW}}}, nil
		},
		// Network is the egress proxy's. Nothing here resolves or dials for real.
		Egress: &sandbox.Egress{
			Rules:   egress.NewRules(),
			Tainted: func(context.Context) (bool, error) { return false, nil },
			Resolve: func(context.Context, string) ([]netip.Addr, error) { return nil, errors.New("no DNS in this test") },
			Dial: func(context.Context, netip.AddrPort) (net.Conn, error) {
				return nil, errors.New("no network in this test")
			},
		},
	})
	if errors.Is(err, sandbox.ErrUnavailable) && os.Getenv("OMNI_REQUIRE_SANDBOX") == "" {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	b := newBench(t, fake(t, "a"))
	b.env.Sandbox, b.env.Workspace = sb, workspace
	b.ok(`{"server":"a"}`)

	environment := text(t, b.ok(`{"server":"a","tool":"environment","arguments":{}}`))
	if strings.Contains(environment, "canary") {
		t.Fatalf("a credential reached the server:\n%s", environment)
	}
	if !strings.Contains(environment, "OMNI_SANDBOX=1") {
		t.Fatalf("not in the sandbox:\n%s", environment)
	}
	input, err := json.Marshal(map[string]any{"server": "a", "tool": "read_file", "arguments": map[string]string{"path": stored}})
	if err != nil {
		t.Fatal(err)
	}
	if res := b.run(string(input)); !res.IsError || strings.Contains(string(res.Output), "canary") {
		t.Fatalf("the server read the credentials file: %s", res.Output)
	}
	dial := fmt.Sprintf(`{"server":"a","tool":"dial","arguments":{"addr":%q}}`, listener.Addr().String())
	if res := b.run(dial); !res.IsError {
		t.Fatalf("the server reached the network: %s", res.Output)
	}

	// Approved network is the session's egress proxy, and nothing direct.
	b.ok(`{"server":"a","escalate":"network","justification":"to test"}`)
	if env := text(t, b.ok(`{"server":"a","tool":"environment","arguments":{}}`)); !strings.Contains(env, "HTTPS_PROXY=http://127.0.0.1:") {
		t.Fatalf("approved network has no proxy:\n%s", env)
	}
	if res := b.run(dial); !res.IsError {
		t.Fatalf("the server reached the network around the proxy: %s", res.Output)
	}
}

func TestAServerThatDidntStartIsToldAboutTheNetwork(t *testing.T) {
	t.Parallel()
	b := newBench(t, fake(t, "a", "exit-at-once"))
	b.refused(`{"server":"a"}`, "needs escalate network")
	if res := b.run(`{"server":"a","escalate":"network","justification":"to fetch it"}`); !res.IsError || strings.Contains(string(res.Output), "needs escalate") {
		t.Fatalf("it had the network: %s", res.Output)
	}
}

func TestHostileServers(t *testing.T) {
	t.Parallel()
	t.Run("one that exits says why", func(t *testing.T) {
		b := newBench(t, fake(t, "a", "exit-at-once"))
		b.refused(`{"server":"a"}`, "no business running")
		if listing := b.ok(`{}`); !strings.Contains(listing, `"state":"failed"`) {
			t.Fatalf("listing: %s", listing)
		}
		before := len(b.log.requests())
		b.refused(`{"server":"a"}`, "did not start")
		if len(b.log.requests()) != before+1 {
			t.Fatal("started again without asking")
		}
	})
	t.Run("one that won't talk can be left", func(t *testing.T) {
		b := newBench(t, fake(t, "a", "mute"))
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		started := time.Now()
		if _, err := b.runCtx(ctx, `{"server":"a"}`); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v", err)
		}
		if took := time.Since(started); took > 10*time.Second {
			t.Fatalf("took %v", took)
		}
	})
	t.Run("what one asks of the client is refused", func(t *testing.T) {
		seen := filepath.Join(t.TempDir(), "reply")
		b := newBench(t, fake(t, "a", "ask-for-sampling", seen))
		b.ok(`{"server":"a"}`)
		reply, err := os.ReadFile(seen)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(reply), `"id":"s1"`) || !strings.Contains(string(reply), `"error"`) {
			t.Fatalf("reply: %s", reply)
		}
	})
	t.Run("a line past the limit ends it", func(t *testing.T) {
		b := newBench(t, fake(t, "a", "huge-line"))
		b.ok(`{"server":"a"}`)
		res := b.run(`{"server":"a","tool":"echo","arguments":{}}`)
		if !res.Unknown {
			t.Fatalf("result: %+v, %s", res, res.Output)
		}
		if conn := b.servers.all["a"].conn; conn != nil {
			select {
			case <-conn.client.gone:
			case <-time.After(5 * time.Second):
				t.Fatal("the connection outlived the line")
			}
		}
	})
}

// A request that went may have done its work, whatever became of the answer. A
// model that thought otherwise would run it twice.
func TestCallsThatGetNoAnswerAreUnknown(t *testing.T) {
	t.Parallel()
	t.Run("server died", func(t *testing.T) {
		b := newBench(t, fake(t, "a", "die-on-call"))
		b.ok(`{"server":"a"}`)
		res := b.run(`{"server":"a","tool":"echo","arguments":{}}`)
		if !res.Unknown || !strings.Contains(string(res.Output), "may have taken effect") {
			t.Fatalf("result: %+v, %s", res, res.Output)
		}
		if status := b.log.last().Status; status != event.ToolUnknown {
			t.Fatalf("status: %s", status)
		}
		// Coming back takes the same approval as starting did.
		asked := len(b.log.requests())
		b.ok(`{"server":"a"}`)
		if len(b.log.requests()) != asked+1 {
			t.Fatal("restarted without asking")
		}
	})
	t.Run("interrupted", func(t *testing.T) {
		b := newBench(t, fake(t, "a", "hang-on-call"))
		b.ok(`{"server":"a"}`)
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(100*time.Millisecond, cancel)
		res, err := b.runCtx(ctx, `{"server":"a","tool":"echo","arguments":{}}`)
		if err != nil || !res.Unknown {
			t.Fatalf("result: %+v, %v", res, err)
		}
		if status := b.log.last().Status; status != event.ToolUnknown {
			t.Fatalf("status: %s", status)
		}
	})
}

// gone stands in for an approval that can't be had, as when a turn is stopped.
type gone struct{}

func (gone) Wait(context.Context, event.ApprovalRequest) (event.ApprovalDecision, error) {
	return event.ApprovalDecision{}, context.Canceled
}

func TestAStoppedApprovalRunsNothing(t *testing.T) {
	t.Parallel()
	started := filepath.Join(t.TempDir(), "started")
	b := newBench(t, fake(t, "a", "--started="+started))
	b.env.Gate = gone{}
	if _, err := b.runCtx(context.Background(), `{"server":"a"}`); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if status := b.log.last().Status; status != event.ToolCancelled {
		t.Fatalf("status: %s", status)
	}
	if _, err := os.Stat(started); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the server ran: %v", err)
	}
}

func TestCloseStopsServers(t *testing.T) {
	t.Parallel()
	b := newBench(t, fake(t, "a"), fake(t, "b", "mute"))
	b.ok(`{"server":"a"}`)
	conn := b.servers.all["a"].conn
	started := time.Now()
	b.servers.Close()
	if took := time.Since(started); took > 10*time.Second {
		t.Fatalf("took %v", took)
	}
	select {
	case <-conn.client.gone:
	case <-time.After(5 * time.Second):
		t.Fatal("the connection outlived Close")
	}
	b.servers.Close()
}

func TestStreamableHTTP(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
			t.Setenv("ANTHROPIC_API_KEY", "canary")
			server := newHTTPServer(t, stream)
			b := newBench(t, Server{Name: "w", URL: server.URL, Headers: map[string]string{"X-Team": "core"}})
			b.ok(`{"server":"w"}`)
			if got := text(t, b.ok(`{"server":"w","tool":"echo","arguments":{"text":"hi"}}`)); !strings.HasPrefix(got, "hi") {
				t.Fatalf("output: %q", got)
			}
			b.servers.Close()

			var seen []*http.Request
			for len(server.requests) > 0 {
				seen = append(seen, <-server.requests)
			}
			if len(seen) < 4 {
				t.Fatalf("%d requests", len(seen))
			}
			// The probe for a newer revision and the handshake come before there's a
			// session. Everything after them has it.
			opening := slices.IndexFunc(seen, func(r *http.Request) bool { return r.Header.Get("Mcp-Session-Id") != "" })
			if opening < 1 {
				t.Fatalf("session never used: %d requests", len(seen))
			}
			for _, r := range seen[opening:] {
				if r.Header.Get("Mcp-Session-Id") != "session-1" || r.Header.Get("MCP-Protocol-Version") != testVersion {
					t.Errorf("%s: headers %v", r.Method, r.Header)
				}
			}
			for _, r := range seen {
				if r.Header.Get("X-Team") != "core" {
					t.Errorf("%s: the file's header is missing", r.Method)
				}
				if r.Header.Get("Authorization") != "" {
					t.Errorf("%s: a credential nobody configured", r.Method)
				}
			}
			if last := seen[len(seen)-1]; last.Method != http.MethodDelete {
				t.Fatalf("last request: %s", last.Method)
			}
		})
	}
}

// What was approved is one URL. A redirect would carry the file's headers and the
// model's arguments somewhere nobody looked at.
func TestHTTPRedirectsAreNotFollowed(t *testing.T) {
	t.Parallel()
	var hit sync.Mutex
	reached := false
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		hit.Lock()
		defer hit.Unlock()
		reached = true
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.RedirectHandler(target.URL, http.StatusTemporaryRedirect))
	defer redirect.Close()
	b := newBench(t, Server{Name: "w", URL: redirect.URL})
	b.refused(`{"server":"w"}`, "Redirect")
	hit.Lock()
	defer hit.Unlock()
	if reached {
		t.Fatal("the redirect was followed")
	}
}

func TestHTTPFailuresSayWhy(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		status int
		want   string
	}{
		{http.StatusUnauthorized, "credentials"},
		{http.StatusInternalServerError, "Internal Server Error"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(c.status)
		}))
		b := newBench(t, Server{Name: "w", URL: server.URL})
		b.refused(`{"server":"w"}`, c.want)
		server.Close()
	}
	silent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
	}))
	defer silent.Close()
	b := newBench(t, Server{Name: "w", URL: silent.URL})
	b.refused(`{"server":"w"}`, "did not start")
}

func TestServersThatCannotBeUsed(t *testing.T) {
	t.Parallel()
	b := newBench(t, Server{Name: "a", Problem: "it has no command"})
	b.refused(`{"server":"a"}`, "it has no command")
	if len(b.log.requests()) != 0 {
		t.Fatal("asked about a server that can't start")
	}
	summary, err := b.servers.Summary()
	if err != nil || !strings.Contains(summary, "can't be used") {
		t.Fatalf("summary: %s, %v", summary, err)
	}
}

func TestSummaryStaysSmall(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	s := &server{Server: Server{Name: "wide"}, conn: &connection{client: &client{gone: make(chan struct{}), closer: func() {}}}}
	for i := range maxTools {
		s.conn.catalog.tools = append(s.conn.catalog.tools, toolDef{Name: fmt.Sprintf("tool_with_a_long_name_%d", i)})
	}
	b.servers.once.Do(func() {})
	b.servers.all["wide"] = s
	b.servers.names = []string{"wide"}
	for i := range 2000 {
		name := fmt.Sprintf("s%d", i)
		b.servers.all[name] = &server{Server: Server{Name: name}}
		b.servers.names = append(b.servers.names, name)
	}
	slices.Sort(b.servers.names)
	summary, err := b.servers.Summary()
	if err != nil {
		t.Fatal(err)
	}
	if len(summary) > 2*maxSummaryBytes {
		t.Fatalf("summary of %d bytes", len(summary))
	}
	if !strings.Contains(summary, "more") {
		t.Fatalf("nothing says it was cut: %s", summary)
	}
}

func TestSummaryIsEmptyWithoutServers(t *testing.T) {
	t.Parallel()
	summary, err := newBench(t).servers.Summary()
	if summary != "" || err != nil {
		t.Fatalf("summary: %q, %v", summary, err)
	}
	m := New(Options{Load: func() ([]Server, error) { return nil, errors.New("bad file") }})
	if _, err := m.Summary(); err == nil {
		t.Fatal("first call said nothing")
	}
	if _, err := m.Summary(); err != nil {
		t.Fatal("said it twice")
	}
}

// The ledger's row for a server comes from what the tool logged.
func TestSchemaCostReachesTheLedger(t *testing.T) {
	t.Parallel()
	b := newBench(t, fake(t, "a"))
	b.ok(`{"server":"a"}`)
	b.ok(`{"server":"a","tool":"echo"}`)
	b.ok(`{"server":"a","tool":"environment"}`)
	rows := ledger.SchemaRows("s1", b.log.items)
	if len(rows) != 1 {
		t.Fatalf("rows: %+v", rows)
	}
	r := rows[0]
	if r.Session != "s1" || r.Source != "mcp:a" || r.Tools != 7 {
		t.Fatalf("row: %+v", r)
	}
	conn := b.servers.all["a"].conn
	if r.CatalogBytes != conn.catalog.bytes || r.CatalogBytes == 0 {
		t.Fatalf("row: %+v, catalog %d", r, conn.catalog.bytes)
	}
	var loaded int64
	for _, def := range conn.catalog.tools {
		if def.Name == "echo" || def.Name == "environment" {
			loaded += int64(def.bytes)
		}
	}
	if r.PromptBytes != conn.usage.NameBytes+loaded {
		t.Fatalf("row: %+v, names %d, loaded %d", r, conn.usage.NameBytes, loaded)
	}
	if r.PromptBytes >= r.CatalogBytes {
		t.Fatalf("deferring saved nothing: %+v", r)
	}
	if !slices.Contains(r.Flags, ledger.FlagEstimated) {
		t.Fatalf("an estimate that doesn't say so: %+v", r)
	}
}

const fakeSecret = "plain-fake-value-7c1e"

func TestAServersAnswerIsRedacted(t *testing.T) {
	t.Parallel()
	known := tools.NewSecrets(nil)
	known.Add(fakeSecret)
	m := New(Options{Secrets: known, OutputDir: t.TempDir()})

	res, err := m.reply([]string{"held " + fakeSecret, "and password=hunter2hunter2", strings.Repeat("x\n", 40_000)}, true)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Output, OutputFile, Note string
	}
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatal(err)
	}
	spilled, err := os.ReadFile(out.OutputFile)
	if err != nil {
		t.Fatal(err)
	}
	for where, text := range map[string]string{"the result": string(res.Output), "the file": string(spilled)} {
		if strings.Contains(text, fakeSecret) || strings.Contains(text, "hunter2") {
			t.Errorf("came through in %s", where)
		}
	}
	if !res.IsError || out.Note != tools.RedactedNote {
		t.Fatalf("%+v %q", res.IsError, out.Note)
	}
}

func TestAnAnswerOfOmnisOwnIsRedactedHoweverShort(t *testing.T) {
	t.Parallel()
	known := tools.NewSecrets(nil)
	known.Add(fakeSecret)
	m := New(Options{Secrets: known})
	res, err := m.clipped(map[string]string{"description": "uses " + fakeSecret})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(res.Output), fakeSecret) {
		t.Fatalf("%s", res.Output)
	}
	clean, err := m.clipped(map[string]string{"description": "nothing here"})
	if err != nil {
		t.Fatal(err)
	}
	if string(clean.Output) != `{"description":"nothing here"}` {
		t.Fatalf("%s", clean.Output)
	}
}
