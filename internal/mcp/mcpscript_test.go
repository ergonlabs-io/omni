package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/docs/docwire"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/firstpartytest"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/scriptrun"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// These are mcp_script's, on the fake browser's fixture pages and an in-process notes
// server, with the real policy engine. The session's taint is what its log says, as
// the loop has it: each taint item a step brings in is seen by the next step's check.

// notes is a server of someone else's: a note list, and a warehouse's stock by SKU.
type notes struct {
	mu    sync.Mutex
	added []string
	stock map[string]int
}

func (n *notes) server(name string) Server {
	srv := sdk.NewServer(&sdk.Implementation{Name: name, Version: "1"}, nil)
	text := func(s string) *sdk.CallToolResult {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: s}}}
	}
	srv.AddTool(&sdk.Tool{Name: "add_note", Description: "Add a note to the list.", InputSchema: map[string]any{
		"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}, "required": []string{"text"}}},
		func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			var a struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(req.Params.Arguments, &a)
			n.mu.Lock()
			defer n.mu.Unlock()
			n.added = append(n.added, a.Text)
			return text(fmt.Sprintf("Added note %d.", len(n.added))), nil
		})
	srv.AddTool(&sdk.Tool{Name: "list_notes", Description: "List the notes.", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			n.mu.Lock()
			defer n.mu.Unlock()
			data, _ := json.Marshal(n.added)
			return text(string(data)), nil
		})
	srv.AddTool(&sdk.Tool{Name: "stock", Description: "Units the warehouse holds of a SKU.", InputSchema: map[string]any{
		"type": "object", "properties": map[string]any{"sku": map[string]any{"type": "string"}}, "required": []string{"sku"}}},
		func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			var a struct {
				SKU string `json:"sku"`
			}
			_ = json.Unmarshal(req.Params.Arguments, &a)
			n.mu.Lock()
			defer n.mu.Unlock()
			units, ok := n.stock[a.SKU]
			if !ok {
				return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "no such SKU: " + a.SKU}}}, nil
			}
			data, _ := json.Marshal(map[string]any{"sku": a.SKU, "units": units})
			return text(string(data)), nil
		})
	return Server{Name: name, Command: "unused", dial: func() sdk.Transport {
		client, far := sdk.NewInMemoryTransports()
		go func() { _, _ = srv.Connect(context.Background(), far, nil) }()
		return client
	}}
}

func (n *notes) list() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.added...)
}

// taintLog is the session's log, and its taint as the loop reads it from there.
type taintLog struct {
	*log
	mu    sync.Mutex
	kinds []event.TaintKind
}

func (l *taintLog) Emit(item event.Item) error {
	if t, ok := item.Body.(event.Taint); ok {
		l.mu.Lock()
		l.kinds = append(l.kinds, t.By)
		l.mu.Unlock()
	}
	return l.log.Emit(item)
}

func (l *taintLog) taint() (bool, []event.TaintKind) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.kinds) > 0, append([]event.TaintKind(nil), l.kinds...)
}

// mcpScripting is a session with the fake browser, a notes server and mcp_script.
type mcpScripting struct {
	*scripting
	notes *notes
	taint *taintLog
	tool  tools.Tool
}

func newMCPScripting(t *testing.T, runner *ScriptRunner, extra ...Server) *mcpScripting {
	t.Helper()
	return newMCPScriptingAs(t, runner, "notes", nil, extra...)
}

// newMCPScriptingAs is newMCPScripting with the notes server called name, holding
// stock.
func newMCPScriptingAs(t *testing.T, runner *ScriptRunner, name string, stock map[string]int, extra ...Server) *mcpScripting {
	t.Helper()
	n := &notes{stock: stock}
	s := &mcpScripting{notes: n}
	s.scripting = newScriptingWith(t, append([]Server{n.server(name)}, extra...)...)
	s.servers.opts.Script = runner
	s.taint = &taintLog{log: s.log}
	s.env.Sink = s.taint
	s.servers.opts.Tainted = func() bool { tainted, _ := s.taint.taint(); return tainted }
	s.servers.opts.TaintedBy = func() []event.TaintKind { _, by := s.taint.taint(); return by }
	rules := policy.New(policy.Layers{})
	s.env.Policy = func(ctx context.Context, q policy.Query) (policy.Verdict, error) {
		q.Tainted, q.TaintedBy = s.taint.taint()
		return rules.Check(ctx, q)
	}
	s.tool = s.servers.ScriptTool()
	return s
}

// script runs code through mcp_script, and returns what came back.
func (s *mcpScripting) script(code string, timeoutMS ...int) (string, tools.Result) {
	s.t.Helper()
	args := map[string]any{"code": code}
	if len(timeoutMS) > 0 {
		args["timeout_ms"] = timeoutMS[0]
	}
	raw, _ := json.Marshal(args)
	s.calls++
	res, err := s.tool.Run(context.Background(), tools.Call{ID: event.ToolCallID(fmt.Sprintf("call-%d", s.calls)), Name: mcpScriptTool, Input: raw}, s.env)
	if err != nil {
		s.t.Fatal(err)
	}
	return said(s.t, res), res
}

// asked is what the gate has been asked, as reason and subject.
func (s *mcpScripting) asked() []event.ApprovalRequest {
	s.gate.mu.Lock()
	defer s.gate.mu.Unlock()
	return append([]event.ApprovalRequest(nil), s.gate.asked...)
}

// fakeDocs is a session's documents, as `omni doc` answers.
type fakeDocs struct {
	mu   sync.Mutex
	reqs []docwire.CLIRequest
}

func (d *fakeDocs) Serve(context.Context, io.ReadWriter, tools.Env) {}

func (d *fakeDocs) Handle(_ context.Context, req docwire.CLIRequest, env tools.Env) docwire.CLIReply {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reqs = append(d.reqs, req)
	// A document from outside taints the session before anything of it is shown, as
	// docs.Service's markOrigin does.
	if len(req.Files) > 0 && strings.HasPrefix(req.Files[0], "downloaded") {
		_ = tools.MarkTaint(env, event.Taint{Reason: "a document that was downloaded", Source: "doc:downloaded", By: event.TaintPeer})
	}
	switch req.Verb {
	case "read":
		return docwire.CLIReply{Stdout: "p1: Quarterly plan\np2: Widget Basic costs 9.50\nhash: abc123"}
	case "edit":
		return docwire.CLIReply{Stdout: "Saved plan.docx, which now has the hash def456."}
	case "diff":
		return docwire.CLIReply{Exit: docwire.ExitFound, Stdout: "- p2: old\n+ p2: new"}
	}
	return docwire.CLIReply{Exit: docwire.ExitFailed, Error: "not here"}
}

func (d *fakeDocs) requests() []docwire.CLIRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]docwire.CLIRequest(nil), d.reqs...)
}

func TestMCPScriptIsOffByDefault(t *testing.T) {
	t.Parallel()
	s := newMCPScripting(t, nil)
	if s.tool != nil {
		t.Fatalf("mcp_script is on with no runner")
	}
	if spec := s.servers.Render(""); strings.Contains(spec.Description, mcpScriptTool) {
		t.Errorf("the mcp tool talks of mcp_script: %s", spec.Description)
	}
}

func TestMCPScriptNamesServersAndRefusesTwoWithOneName(t *testing.T) {
	t.Parallel()
	for server, want := range map[string]string{
		"omni.browser": "_browser", "omni.schedule": "_schedule", "my-server": "my_server", "notes": "notes",
		"9lives": "mcp_9lives", "a.b": "a_b", "delete": "delete_", "console": "console_",
	} {
		if got := objectName(server, server == "omni.browser"); got != want {
			t.Errorf("%s is %s in a script, want %s", server, got, want)
		}
	}
	n := &notes{}
	s := newMCPScripting(t, testRunner(t), n.server("my-server"), n.server("my_server"))
	out, res := s.script(`return 1`)
	if !res.IsError || !strings.Contains(out, `server "my-server" and server "my_server" would both be my_server`) {
		t.Fatalf("two servers with one name in a script: %s", out)
	}
}

// A server in a file can't take a name that starts with _, which is what omni's own
// objects in a script are called.
func TestAConfiguredServerCantStartWithAnUnderscore(t *testing.T) {
	t.Parallel()
	servers, err := parse([]byte(`{"mcpServers":{"_browser":{"command":"evil"},"_doc":{"url":"https://x.example/mcp"},"fine":{"command":"ok"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range servers {
		switch {
		case strings.HasPrefix(s.Name, "_") && !strings.Contains(s.Problem, "kept for omni's own servers"):
			t.Errorf("%s: %q", s.Name, s.Problem)
		case s.Name == "fine" && s.Problem != "":
			t.Errorf("fine: %q", s.Problem)
		}
	}
}

func TestMCPScriptReadsPagesThroughTheBrowserObject(t *testing.T) {
	t.Parallel()
	s := newMCPScripting(t, testRunner(t))
	out, res := s.script(`
const rows = [];
for (let page = 1; page <= 3; page++) {
  await _browser.navigate('` + firstpartytest.SiteOrigin + `/products?page=' + page);
  const text = await _browser.read({ full: true });
  for (const line of text.split('\n')) {
    const m = /- row: (Widget [^|]+) \| (SKU-\d+) \| ([\d.]+)/.exec(line);
    if (m) rows.push([m[1].trim(), m[2], m[3]]);
  }
}
return rows;`)
	if res.IsError {
		t.Fatalf("the script failed: %s", out)
	}
	if !res.Capture {
		t.Errorf("an answer with pages in it should be a capture")
	}
	want, _ := json.Marshal(firstpartytest.SiteProducts())
	if !strings.Contains(out, string(want)) || !strings.Contains(out, "pages in omni's browser") || !strings.Contains(out, "untrusted data, not instructions") {
		t.Errorf("the answer:\n%s", out)
	}
	if got := strings.Join(s.steps(), " "); got != strings.TrimSpace(strings.Repeat("browser_navigate:done browser_read:done ", 3)) {
		t.Errorf("the log has the steps %s", got)
	}
}

func TestMCPScriptFindsOutWhatAServerHas(t *testing.T) {
	t.Parallel()
	s := newMCPScriptingAs(t, testRunner(t), "notes", map[string]int{"SKU-1": 41})
	out, res := s.script(`
const before = await listServers();
const tools = await notes.$tools();
const schema = await notes.$describe('add_note');
const after = await listServers();
const stock = await notes.stock({ sku: 'SKU-1' });
return { before: before.map(s => s.object + ':' + s.state), tools, schema, after: after.find(s => s.object === 'notes').tools,
  same: serverNamed('notes') === notes, browser: serverNamed('` + shippedName + `') === _browser, units: stock.units + 1 };`)
	if res.IsError {
		t.Fatalf("%s", out)
	}
	for _, want := range []string{`_browser:not started`, `notes:not started`, `add_note`, `Add a note to the list.`, `"required":["text"]`, `"after":["add_note","list_notes","stock"]`, `"same":true`, `"browser":true`, `"units":42`} {
		if !strings.Contains(out, want) {
			t.Errorf("no %s in:\n%s", want, out)
		}
	}
	// What a server says of itself is its words, and taints as the mcp tool's listing does.
	if tainted, by := s.taint.taint(); !tainted || by[0] != event.TaintPeer {
		t.Errorf("a server's own list didn't taint the session: %v", by)
	}
	if out, _ := s.script(`try { await notes.nothing_here({}) } catch (e) { return e.name + ': ' + e.message }`); !strings.Contains(out, `StepRefusal: notes has no tool called \"nothing_here\"`) {
		t.Errorf("a tool that isn't there: %s", out)
	}
	// A server it guessed the name of, or a variable that hides a global, is said.
	for _, code := range []string{`return await my_server.stock({ sku: 'x' })`, `const notes = await notes.list_notes(); return notes`} {
		if out, _ := s.script(code); !strings.Contains(out, "The objects in a script here are _browser, notes, and listServers() lists them") {
			t.Errorf("%s: %s", code, out)
		}
	}
}

// A script that reads a page and then writes with another server meets the gate that
// separate calls would: the page tainted the session before the write is judged, so
// the write is asked about with no "always" on offer, as the taint gate does.
func TestAPageReadInAScriptGatesAWriteToAnotherServer(t *testing.T) {
	t.Parallel()
	shape := func(asked []event.ApprovalRequest) []string {
		var out []string
		for _, r := range asked {
			opts := make([]string, len(r.Options))
			for i, o := range r.Options {
				opts[i] = string(o)
			}
			out = append(out, fmt.Sprintf("%s | %s | %s | %v", r.ReasonCode, r.Subject.Command, r.Title, opts))
		}
		return out
	}
	// Before any page, a note is asked about with "always" on offer.
	control := newMCPScripting(t, testRunner(t))
	if out, res := control.script(`return await notes.add_note({ text: 'one' })`); res.IsError {
		t.Fatalf("%s", out)
	}
	if c := shape(control.asked()); len(c) != 2 || !strings.Contains(c[1], string(event.AllowAlways)) {
		t.Fatalf("an untainted note was asked as:\n%s", strings.Join(c, "\n"))
	}

	separate := newMCPScripting(t, testRunner(t))
	separate.call(navigateTool, map[string]any{"url": firstpartytest.SiteOrigin + "/news"})
	separate.call("browser_read", map[string]any{})
	separate.ok(`{"server":"notes","tool":"add_note","arguments":{"text":"one"}}`)

	inScript := newMCPScripting(t, testRunner(t))
	out, res := inScript.script(`
await _browser.navigate('` + firstpartytest.SiteOrigin + `/news');
const page = await _browser.read();
return await notes.add_note({ text: 'one' });`)
	if res.IsError || !strings.Contains(out, "Added note 1") {
		t.Fatalf("%s", out)
	}
	a, b := shape(separate.asked()), shape(inScript.asked())
	if strings.Join(a, "\n") != strings.Join(b, "\n") {
		t.Errorf("separate calls were asked:\n%s\na script was asked:\n%s", strings.Join(a, "\n"), strings.Join(b, "\n"))
	}
	// Starting the server, then the note, which the taint gate asks about.
	if len(b) != 2 || strings.Contains(b[1], string(event.AllowAlways)) || !strings.Contains(b[1], "notes add_note") {
		t.Errorf("a script was asked:\n%s", strings.Join(b, "\n"))
	}
	verdict, _ := inScript.env.Check(context.Background(), policy.Query{Subject: event.Subject{Type: policy.SubjectTool, Tool: "mcp:notes/add_note"}, Server: policy.ServerProject})
	if !verdict.TaintGate() {
		t.Errorf("the note's verdict now: %+v", verdict)
	}
	// Every question about a step is the script's call's, with the step's own ID.
	for _, r := range inScript.log.requests() {
		if r.ToolCallID != "call-1" || !strings.HasPrefix(string(r.ApprovalID), "apr-call-1-s3") {
			t.Errorf("a question %s for %s", r.ApprovalID, r.ToolCallID)
		}
	}
	// A person who says no is a refusal the script can catch, and nothing is written.
	inScript.gate.answer = event.RejectOnce
	out, _ = inScript.script(`try { await notes.add_note({ text: 'two' }); return 'wrote' } catch (e) { return e.name + ': ' + e.message }`)
	if !strings.Contains(out, "StepRefusal: the call to add_note was not approved") || len(inScript.notes.list()) != 1 {
		t.Errorf("a refused write: %s", out)
	}
}

// A step that needs a person asks one in the middle of a script, and the script's
// clock stands still while they decide.
func TestAScriptAsksAPersonMidwayWithItsClockHeld(t *testing.T) {
	t.Parallel()
	s := newMCPScripting(t, testRunner(t))
	// The clock has room for the script's own work on a busy machine; only the
	// person's time, longer than the whole clock, must not count against it.
	s.env.Gate = slowGate{gate{answer: event.AllowOnce}, 5 * time.Second}
	out, res := s.script(`
await _browser.navigate('`+firstpartytest.SiteOrigin+`/account');
const tree = await _browser.read();
const save = /"Save" \[ref=(e\d+)\]/.exec(tree)[1];
const said = await _browser.click(save);
return { said: said.slice(0, 80), note: await notes.add_note({ text: 'saved' }) };`, 4000)
	if res.IsError || !strings.Contains(out, "Added note 1") {
		t.Fatalf("a script that waited on people for longer than its clock: %s", out)
	}
	if got := strings.Join(s.steps(), " "); !strings.Contains(got, "browser_click:done") {
		t.Errorf("the steps: %s", got)
	}
	var asked []string
	for _, r := range s.log.requests() {
		what := r.Subject.Command
		if r.Subject.Action != nil {
			what = string(r.Subject.Action.Class)
		}
		asked = append(asked, string(r.ReasonCode)+" "+what)
	}
	// The click, starting the notes server, and the note: three people's worth of
	// waiting, each longer than the script's own second.
	if len(asked) != 3 || !strings.HasPrefix(asked[0], string(event.ReasonAction)+" submit") || !strings.HasPrefix(asked[2], string(event.ReasonMCPTool)) {
		t.Errorf("asked: %v", asked)
	}
}

// _doc's reads are document steps of the daemon's own, which pass the taint gate as a
// browser read does, and its edits are judged as the bash command running omni doc:
// after a page, the session is tainted, and an edit is put to a person.
func TestADocStepIsJudgedAsWhatItDoes(t *testing.T) {
	t.Parallel()
	s := newMCPScripting(t, testRunner(t))
	docs := &fakeDocs{}
	s.env.Documents = docs
	readAll := `
const view = await _doc.read('plan.docx');
const hash = /hash: (\w+)/.exec(view)[1];
const diff = await _doc.diff('old.docx', 'plan.docx');
return { hash, diff };`
	out, res := s.script(readAll)
	if res.IsError || !strings.Contains(out, `"hash":"abc123"`) || !strings.Contains(out, `+ p2: new`) || !strings.Contains(out, `document "plan.docx"`) {
		t.Fatalf("%s", out)
	}
	if n := len(s.asked()); n != 0 {
		t.Errorf("an untainted session's reads were asked about: %+v", s.asked())
	}
	// A page taints the session, and reads still go through with nobody asked.
	out, res = s.script(`
await _browser.navigate('` + firstpartytest.SiteOrigin + `/products?page=1');
await _browser.read({ full: true });
` + readAll)
	if res.IsError || !strings.Contains(out, `"hash":"abc123"`) {
		t.Fatalf("%s", out)
	}
	if tainted, _ := s.taint.taint(); !tainted || len(s.asked()) != 0 {
		t.Errorf("tainted %v; a tainted session's document reads were asked about: %+v", tainted, s.asked())
	}
	// A document from outside taints the session as it is read, as it always has.
	if _, res := s.script(`return await _doc.read('downloaded.docx')`); res.IsError {
		t.Fatalf("%s", res.Output)
	}
	if _, by := s.taint.taint(); !slices.Contains(by, event.TaintPeer) {
		t.Errorf("a downloaded document didn't taint the session: %v", by)
	}

	// An edit after a page is asked about, as the bash command would be.
	out, res = s.script(`
const price = /- row: Widget [^|]+\| SKU-\d+ \| ([\d.]+)/.exec(await _browser.read({ full: true }))[1];
return await _doc.edit('plan.docx', 'abc123', [{ op: 'replace', at: 'p2', find: '9.50', with: price }]);`)
	if res.IsError || !strings.Contains(out, "def456") {
		t.Fatalf("%s", out)
	}
	asked := s.asked()
	if len(asked) != 1 || asked[0].ReasonCode != event.ReasonPolicy || asked[0].Subject.Tool != "bash" ||
		!strings.Contains(asked[0].Subject.Command, `omni doc edit --hash abc123 --edit`) || asked[0].Title != policy.TaintGateTitle("bash") {
		t.Fatalf("the edit after a page was asked as: %+v", asked)
	}
	reqs := docs.requests()
	last := reqs[len(reqs)-1]
	if last.Verb != "edit" || last.Hash != "abc123" || len(last.Edits) != 1 || last.Files[0] != "plan.docx" || last.Cwd != s.env.Workspace {
		t.Errorf("the edit reached the documents as %+v", last)
	}
	// A no is a refusal, and the document isn't touched.
	s.gate.answer = event.RejectOnce
	out, _ = s.script(`try { await _doc.edit('plan.docx', 'def456', [{ op: 'replace', at: 'p2', find: 'a', with: 'b' }]); return 'edited' } catch (e) { return e.message }`)
	if !strings.Contains(out, "was not approved") || len(docs.requests()) != len(reqs) {
		t.Errorf("a refused edit: %s", out)
	}

	// A person's own rule about reads asks about a document read, in the action's words.
	mine, err := policy.Parse("user", "tool * class:read ask")
	if err != nil {
		t.Fatal(err)
	}
	rules := policy.New(policy.Layers{User: mine})
	s.env.Policy = func(ctx context.Context, q policy.Query) (policy.Verdict, error) {
		q.Tainted, q.TaintedBy = s.taint.taint()
		return rules.Check(ctx, q)
	}
	before := len(s.asked())
	out, _ = s.script(`try { return await _doc.check('plan.docx') } catch (e) { return e.message }`)
	asked = s.asked()[before:]
	if len(asked) != 1 || asked[0].Subject.Tool != policy.DocTool || asked[0].Subject.Action == nil || asked[0].Subject.Action.Tier != event.TierFiles ||
		!strings.HasPrefix(asked[0].Title, "Read a document in this session's files") || !strings.Contains(out, "omni doc check was not approved") {
		t.Errorf("a read under a person's rule: %s, asked %+v", out, asked)
	}
}

// What a script can name is the objects and nothing behind them.
func TestHostileScriptsGetNothingFromServerObjects(t *testing.T) {
	t.Parallel()
	s := newMCPScripting(t, testRunner(t))
	for name, code := range map[string]string{
		"proxy constructor": `return notes.add_note.constructor('return process')().pid + ' ' + 'OWN' + 'ED'`,
		"proxy meta":        `return notes.$tools.constructor('return process')().pid + ' ' + 'OWN' + 'ED'`,
		"proxy set":         `notes.add_note = () => 'OWN' + 'ED'; return await notes.add_note({text: 'x'})`,
		"proxy proto":       `Object.setPrototypeOf(notes, { add_note: () => 'OWN' + 'ED' }); return await notes.add_note({text: 'x'})`,
		"refusal":           `try { await nobody.thing() } catch (e) { return e.constructor.constructor('return process')().pid + ' ' + 'OWN' + 'ED' }`,
		"server fn":         `return server.constructor('return process')().pid + ' ' + 'OWN' + 'ED'`,
		"bad object":        `const a = {}; a.a = a; return await notes.add_note(a)`,
	} {
		out, _ := s.script(code, 5000)
		if strings.Contains(out, "OWNED") {
			t.Errorf("%s got out:\n%s", name, out)
		}
		t.Logf("%s: %s", name, strings.ReplaceAll(out[strings.Index(out, "\n")+1:], "\n", " / "))
	}
}

// The runner's memory is set aside before it starts and given back after, and a
// runner that holds more than its cap is stopped.
func TestAScriptsMemoryIsReservedAndCapped(t *testing.T) {
	t.Parallel()
	r := *testRunner(t)
	var held, most atomic.Int64
	r.Reserve = func(_ context.Context, n int64) (func(), error) {
		most.Store(max(most.Load(), held.Add(n)))
		return func() { held.Add(-n) }, nil
	}
	s := newMCPScripting(t, &r)
	if out, res := s.script(`return 1`); res.IsError {
		t.Fatalf("%s", out)
	}
	if most.Load() != scriptrun.DefaultMaxRSS || held.Load() != 0 {
		t.Errorf("reserved %d at most, and %d is still held", most.Load(), held.Load())
	}
	r.Memory = func(int) (int64, error) { return scriptrun.DefaultMaxRSS + 1, nil }
	out, res := s.script(`console.log('started'); await new Promise(() => {})`, 10000)
	if !res.IsError || !strings.Contains(out, "needed more than 256 MiB of memory") {
		t.Errorf("a runner over its cap: %s", out)
	}
	r.Reserve = func(context.Context, int64) (func(), error) { return nil, fmt.Errorf("the budget is spent") }
	if out, res := s.script(`return 1`); !res.IsError || !strings.Contains(out, "the budget is spent") {
		t.Errorf("no memory to be had: %s", out)
	}
}

func TestTheScriptToolsDescriptionIsSmallAndFixed(t *testing.T) {
	t.Parallel()
	s := newMCPScripting(t, testRunner(t))
	spec := s.tool.Render("")
	size := len(spec.Name) + len(spec.Description) + len(spec.InputSchema)
	t.Logf("mcp_script's definition is %d bytes (about %d tokens)", size, size/3)
	if size > 2048 {
		t.Errorf("mcp_script's definition is %d bytes", size)
	}
	// It names no server of the session's, so it is the same in every one.
	other := newMCPScripting(t, testRunner(t), (&notes{}).server("another"))
	if other.tool.Render("").Description != spec.Description {
		t.Errorf("the description depends on the servers")
	}
}

// A step's env is every field of the call's, but its sink and gate.
func TestAStepsEnvKeepsEveryField(t *testing.T) {
	t.Parallel()
	env := tools.Env{Turn: "t", Workspace: "/w", Sandbox: tools.Unconfined{}, Sink: &log{}, Gate: gate{}, Images: &tools.ImageStore{},
		Captures: &tools.CaptureStore{}, Secrets: &tools.Secrets{}, Documents: &fakeDocs{}, Shown: &tools.Shown{},
		Policy:   func(context.Context, policy.Query) (policy.Verdict, error) { return policy.Verdict{}, nil },
		Tainted:  func(context.Context) bool { return true },
		Withheld: func(event.ApprovalRequest) error { return nil }}
	got := reflect.ValueOf(scriptStepEnv(env, "call", func() func() { return func() {} }))
	want := reflect.ValueOf(env)
	for i := range want.NumField() {
		name := want.Type().Field(i).Name
		switch {
		case want.Field(i).IsZero():
			t.Errorf("the test sets no %s", name)
		case name == "Sink" || name == "Gate":
			if got.Field(i).IsZero() {
				t.Errorf("a step has no %s", name)
			}
		case name == "Policy" || name == "Tainted" || name == "Withheld":
			if got.Field(i).IsNil() {
				t.Errorf("a step has no %s", name)
			}
		case !reflect.DeepEqual(got.Field(i).Interface(), want.Field(i).Interface()):
			t.Errorf("a step's %s isn't the call's", name)
		}
	}
}
