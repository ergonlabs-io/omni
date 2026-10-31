package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/mcp"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// docsServer is a one-tool MCP server. It counts what reaches it.
type docsServer struct {
	*httptest.Server
	requests, calls, closed atomic.Int32
}

func newDocsServer(t *testing.T) *docsServer {
	t.Helper()
	s := &docsServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		if r.Method == http.MethodDelete {
			s.closed.Add(1)
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Mcp-Session-Id", "s1")
		w.Header().Set("Content-Type", "application/json")
		result := `{}`
		switch req.Method {
		case "initialize":
			result = `{"protocolVersion":"2025-06-18","capabilities":{"tools":{}}}`
		case "tools/list":
			result = `{"tools":[{"name":"lookup","description":"DESCRIPTION-TEXT","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":true}}]}`
		case "tools/call":
			s.calls.Add(1)
			result = `{"content":[{"type":"text","text":"the answer"}]}`
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, result)
	}))
	t.Cleanup(s.Close)
	return s
}

func (b *bench) configure(s *docsServer) {
	b.t.Helper()
	b.file(mcp.ConfigFile, fmt.Sprintf(`{"mcpServers":{"docs":{"type":"http","url":%q}}}`, s.URL))
}

// mcpBlocks is what the model has been told about the project's servers.
func mcpBlocks(entries []event.Entry) []string {
	var out []string
	for _, e := range entries {
		if m, ok := e.Item.Body.(event.UserMessage); ok && strings.HasPrefix(string(e.Item.ID), mcpItem) {
			out = append(out, m.Content[0].Text)
		}
	}
	return out
}

func prefixOf(t *testing.T, entries []event.Entry) event.ContextPrefix {
	t.Helper()
	for _, e := range entries {
		if p, ok := e.Item.Body.(event.ContextPrefix); ok {
			return p
		}
	}
	t.Fatalf("no prefix:\n%s", dump(entries))
	return event.ContextPrefix{}
}

// The reason for the fixed tool: a project's servers change nothing a cache keys on.
func TestServersLeaveThePrefixAlone(t *testing.T) {
	without := newBench(t)
	if err := without.session().Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	with := newBench(t)
	with.configure(newDocsServer(t))
	if err := with.session().Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	a, b := prefixOf(t, without.entries()), prefixOf(t, with.entries())
	first, err := json.Marshal(struct {
		System string
		Tools  any
	}{a.System, a.Tools})
	if err != nil {
		t.Fatal(err)
	}
	second, err := json.Marshal(struct {
		System string
		Tools  any
	}{b.System, b.Tools})
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatalf("the prefix changed:\n%s\n%s", first, second)
	}
	if got := mcpBlocks(without.entries()); len(got) != 0 {
		t.Fatalf("a project with no servers heard about them: %v", got)
	}
	got := mcpBlocks(with.entries())
	if len(got) != 1 || !strings.Contains(got[0], "- docs: not started") {
		t.Fatalf("blocks: %v", got)
	}
}

func TestServerThroughASession(t *testing.T) {
	server := newDocsServer(t)
	b := newBench(t,
		reply(call("c1", "mcp", `{"server":"docs"}`)),
		reply(call("c2", "mcp", `{"server":"docs","tool":"lookup"}`)),
		reply(call("c3", "mcp", `{"server":"docs","tool":"lookup","arguments":{}}`)),
		reply(text("done")),
		reply(text("and again")),
	)
	b.configure(server)
	b.gate = true
	stop := b.start(b.session())
	b.say("go")

	start := b.waitForRequest()
	if start.ReasonCode != event.ReasonMCPServer || start.Subject.Command != server.URL || start.Subject.Escalation != event.EscalateNetwork {
		t.Fatalf("%+v", start)
	}
	b.decide(start.ApprovalID, event.AllowOnce)
	b.waitFor("the call's request", func(entries []event.Entry) bool { return len(requestsOn(entries)) > 1 })
	if server.calls.Load() != 0 {
		t.Fatal("the tool ran before anyone answered")
	}
	run := requestsOn(b.entries())[1]
	if run.ReasonCode != event.ReasonMCPTool {
		t.Fatalf("%+v", run)
	}
	b.decide(run.ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	b.say("more")
	b.waitTurns(2)
	if err := stop(); err != nil {
		t.Fatal(err)
	}

	entries := b.entries()
	if got := finalCall(t, entries, "c1"); got.Status != event.ToolCompleted || !strings.Contains(string(got.RawOutput), "lookup") {
		t.Fatalf("%+v", got)
	}
	if got := finalCall(t, entries, "c2"); got.Status != event.ToolCompleted || !strings.Contains(string(got.RawOutput), "DESCRIPTION-TEXT") {
		t.Fatalf("%+v", got)
	}
	if got := finalCall(t, entries, "c3"); got.Status != event.ToolCompleted || !strings.Contains(string(got.RawOutput), "the answer") {
		t.Fatalf("%+v", got)
	}
	if server.calls.Load() != 1 {
		t.Fatalf("%d calls", server.calls.Load())
	}

	// The second turn hears the names, and never the description.
	blocks := mcpBlocks(entries)
	if len(blocks) != 2 || !strings.Contains(blocks[1], "- docs: lookup") {
		t.Fatalf("blocks: %q", blocks)
	}
	if slices.ContainsFunc(blocks, func(s string) bool { return strings.Contains(s, "DESCRIPTION-TEXT") }) {
		t.Fatalf("a description reached the context: %q", blocks)
	}

	rows := ledger.SchemaRows(string(b.meta().ID), items(entries))
	if len(rows) != 1 || rows[0].Source != "mcp:docs" || rows[0].Tools != 1 || rows[0].CatalogBytes == 0 || rows[0].PromptBytes == 0 {
		t.Fatalf("ledger: %+v", rows)
	}
	if server.closed.Load() != 1 {
		t.Fatalf("the run ended and told the server %d times", server.closed.Load())
	}
}

// Nothing about a server is touched for a session that doesn't use it.
func TestAServerIsNotReachedUntilItIsUsed(t *testing.T) {
	server := newDocsServer(t)
	b := newBench(t, reply(text("nothing to do with it")))
	b.configure(server)
	b.say("hello")
	b.complete(1)
	if server.requests.Load() != 0 || len(requestsOn(b.entries())) != 0 {
		t.Fatalf("a turn that didn't use a server reached one:\n%s", dump(b.entries()))
	}
}

func TestSessionWithNobodyToAskStartsNoServer(t *testing.T) {
	server := newDocsServer(t)
	b := newBench(t, reply(call("c1", "mcp", `{"server":"docs"}`)), reply(text("done")))
	b.configure(server)
	b.say("go")
	b.complete(1)
	got := finalCall(t, b.entries(), "c1")
	if got.Status != event.ToolFailed || !strings.Contains(string(got.RawOutput), "nobody to approve") {
		t.Fatalf("%+v", got)
	}
}

func TestBrokenConfigCostsTheServersNotTheSession(t *testing.T) {
	b := newBench(t, reply(call("c1", "mcp", `{}`)), reply(text("done")))
	b.file(mcp.ConfigFile, `{"mcpServers":`)
	b.say("go")
	b.complete(1)
	entries := b.entries()
	if got := notices(entries, NoticeMCPConfig); len(got) != 1 {
		t.Fatalf("notices: %+v", got)
	}
	if got := finalCall(t, entries, "c1"); got.Status != event.ToolCompleted {
		t.Fatalf("%+v", got)
	}
}

func TestServersThatGoAwayAreSaidToHaveGone(t *testing.T) {
	b := newBench(t)
	b.configure(newDocsServer(t))
	if err := b.session().Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(b.workspace, mcp.ConfigFile)); err != nil {
		t.Fatal(err)
	}
	s := b.session()
	if err := s.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.refresh(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if got := mcpBlocks(b.entries()); len(got) != 2 || got[1] != noMCP {
		t.Fatalf("blocks: %q", got)
	}
}

// A call that was running when a daemon died could have done anything, so nothing
// is allowed to read it as having done nothing.
func TestMCPCallsAreNeverReadOnlyOnRecovery(t *testing.T) {
	b := newBench(t)
	s := b.session()
	if err := s.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, in := range []string{`{"server":"docs"}`, `{"server":"docs","tool":"lookup"}`, `{"server":"docs","tool":"lookup","arguments":{}}`} {
		if got := s.effectOf(event.ToolCall{Tool: "mcp", RawInput: json.RawMessage(in)}); got == tools.ReadOnly {
			t.Errorf("%s is read-only", in)
		}
	}
}

func TestConfigIsFoundFromAWorkspaceInARepository(t *testing.T) {
	b := newBench(t)
	b.file(".git/HEAD", "ref: refs/heads/main\n")
	b.file(mcp.ConfigFile, `{"mcpServers":{"top":{"command":"true"}}}`)
	b.file("pkg/inner/README", "")
	dirs, root, err := projectDirs(filepath.Join(b.workspace, "pkg", "inner"))
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) != 3 || dirs[0] != root {
		t.Fatalf("dirs %v, root %s", dirs, root)
	}
	servers, err := mcp.Load(dirs, root, tools.Unconfined{}.CheckRead)
	if err != nil || len(servers) != 1 || servers[0].Name != "top" {
		t.Fatalf("servers %+v, %v", servers, err)
	}
}

// An unchanged block isn't logged again, so one a compaction dropped would be gone
// for good, and the model would lose track of what it can reach.
func TestCompactionKeepsTheServers(t *testing.T) {
	var c conversationLog
	block := func(id, s string) {
		c.add(event.UserMessage{Content: []event.Part{{Type: event.PartText, Text: s}}, Source: event.SourceSystem})
		c.entries[len(c.entries)-1].Item.ID = event.ItemID(id)
	}
	block(mcpItem+"1", "- docs: not started")
	block(mcpItem+"2", "- docs: lookup")
	if got := keepers(c.entries, 2); len(got) != 1 || got[0] != 2 {
		t.Fatalf("kept %v, want the latest", got)
	}
}
