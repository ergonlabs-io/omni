package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/policy"
)

// toolServer offers these tools, and counts what it's asked to run.
type toolServer struct {
	*httptest.Server
	calls atomic.Int32
}

func newToolServer(t *testing.T, names ...string) *toolServer {
	t.Helper()
	var list []map[string]any
	for _, name := range names {
		list = append(list, map[string]any{"name": name, "description": "does " + name, "inputSchema": map[string]any{"type": "object"}})
	}
	tools, err := json.Marshal(map[string]any{"tools": list})
	if err != nil {
		t.Fatal(err)
	}
	s := &toolServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req testRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		result := `{}`
		switch req.Method {
		case "initialize":
			result = `{"protocolVersion":"2025-06-18","capabilities":{"tools":{}}}`
		case "tools/list":
			result = string(tools)
		case "tools/call":
			s.calls.Add(1)
			result = `{"content":[{"type":"text","text":"ran ` + req.Params.Name + `"}]}`
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, result)
	}))
	t.Cleanup(s.Close)
	return s
}

func limited(t *testing.T, server Server, limit config.MCPLimit) *bench {
	t.Helper()
	return newBench(t, Limited([]Server{server}, map[string]config.MCPLimit{server.Name: limit})...)
}

// A test needs both halves: not offered, and refused if the model names it anyway.
// "Refused" means before any of it happens: no approval, and nothing reaches the server.
func TestATurnedOffToolIsNotOfferedAndCantBeCalled(t *testing.T) {
	t.Parallel()
	server := newToolServer(t, "read", "delete")
	b := limited(t, Server{Name: "s", URL: server.URL}, config.MCPLimit{DisabledTools: []string{"delete"}})
	counted := &tally{answer: event.AllowOnce}
	b.env.Gate = counted

	overview := b.ok(`{"server":"s"}`)
	if !strings.Contains(overview, `"read"`) || strings.Contains(overview, "delete") {
		t.Fatalf("overview: %s", overview)
	}
	if listing := b.ok(`{}`); strings.Contains(listing, "delete") {
		t.Fatalf("listing: %s", listing)
	}
	summary, err := b.servers.Summary()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(summary, "- s: read") || strings.Contains(summary, "delete") {
		t.Fatalf("summary: %s", summary)
	}

	asked := len(counted.asked)
	b.refused(`{"server":"s","tool":"delete"}`, "turned off")
	b.refused(`{"server":"s","tool":"delete","arguments":{}}`, "turned off")
	if server.calls.Load() != 0 {
		t.Fatalf("%d calls reached the server", server.calls.Load())
	}
	if len(counted.asked) != asked {
		t.Fatalf("someone was asked about a tool that can't run: %+v", counted.asked[asked:])
	}
	if got := text(t, b.ok(`{"server":"s","tool":"read","arguments":{}}`)); got != "ran read" {
		t.Fatal(got)
	}
}

// Naming a turned off tool is no reason to run the server, or to ask to.
func TestATurnedOffToolStartsNothing(t *testing.T) {
	t.Parallel()
	started := filepath.Join(t.TempDir(), "started")
	b := limited(t, fake(t, "s", "--started="+started), config.MCPLimit{DisabledTools: []string{"echo"}})
	counted := &tally{answer: event.AllowOnce}
	b.env.Gate = counted
	b.refused(`{"server":"s","tool":"echo","arguments":{}}`, "turned off")
	if _, err := os.Stat(started); err == nil || len(counted.asked) != 0 {
		t.Fatalf("it started, or %d approvals: %v", len(counted.asked), err)
	}
}

// Nothing a rule says can put back what a person took away.
func TestNoRuleBringsBackATurnedOffTool(t *testing.T) {
	t.Parallel()
	server := newToolServer(t, "delete")
	b := limited(t, Server{Name: "s", URL: server.URL}, config.MCPLimit{EnabledTools: []string{}})
	b.env.Policy = func(context.Context, policy.Query) (policy.Verdict, error) {
		return policy.Verdict{Decision: policy.Allow}, nil
	}
	b.refused(`{"server":"s","tool":"delete","arguments":{}}`, "turned off")
	if server.calls.Load() != 0 {
		t.Fatal("it ran")
	}
}

func TestEnabledToolsAreExactNames(t *testing.T) {
	t.Parallel()
	names := []string{"read", "read_all", "READ", "reader"}
	for _, tc := range []struct {
		name  string
		limit config.MCPLimit
		want  []string
	}{
		{"nothing said", config.MCPLimit{}, names},
		{"one name", config.MCPLimit{EnabledTools: []string{"read"}}, []string{"read"}},
		{"none", config.MCPLimit{EnabledTools: []string{}}, nil},
		{"not there", config.MCPLimit{EnabledTools: []string{"rea"}}, nil},
		{"a name is not a pattern", config.MCPLimit{EnabledTools: []string{"*", "read*"}}, nil},
		{"disabled beats enabled", config.MCPLimit{EnabledTools: []string{"read", "reader"}, DisabledTools: []string{"read"}}, []string{"reader"}},
		{"disabled is exact too", config.MCPLimit{DisabledTools: []string{"read"}}, []string{"read_all", "READ", "reader"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := limited(t, Server{Name: "s", URL: newToolServer(t, names...).URL}, tc.limit)
			var out struct {
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
			}
			if err := json.Unmarshal([]byte(b.ok(`{"server":"s"}`)), &out); err != nil {
				t.Fatal(err)
			}
			got := map[string]bool{}
			for _, tool := range out.Tools {
				got[tool.Name] = true
			}
			if len(got) != len(tc.want) {
				t.Fatalf("offered %v, want %v", got, tc.want)
			}
			for _, name := range tc.want {
				if !got[name] {
					t.Fatalf("offered %v, want %v", got, tc.want)
				}
			}
		})
	}
}

// A server's lists change while it runs. What's off stays off, or waiting would be all
// a server had to do.
func TestAToolThatTurnsUpLaterIsStillOff(t *testing.T) {
	t.Parallel()
	one := sdk.NewServer(&sdk.Implementation{Name: "s", Version: "1"}, nil)
	add := func(name string) {
		one.AddTool(&sdk.Tool{Name: name, InputSchema: map[string]any{"type": "object"}},
			func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				return &sdk.CallToolResult{}, nil
			})
	}
	add("read")
	server := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return one }, nil))
	t.Cleanup(server.Close)
	b := limited(t, Server{Name: "s", URL: server.URL}, config.MCPLimit{DisabledTools: []string{"delete"}})
	b.ok(`{"server":"s"}`)

	add("delete")
	add("marker")
	waitFor(t, "the new list", func() bool {
		summary, err := b.servers.Summary()
		return err == nil && strings.Contains(summary, "marker")
	})
	if summary, _ := b.servers.Summary(); strings.Contains(summary, "delete") {
		t.Fatalf("summary: %s", summary)
	}
	b.refused(`{"server":"s","tool":"delete","arguments":{}}`, "turned off")
}

// What a person kept can't be crowded out by what they didn't.
func TestToolsThatAreOffDontUseUpTheRoom(t *testing.T) {
	t.Parallel()
	var names []string
	for i := range maxTools + 10 {
		names = append(names, fmt.Sprintf("filler_%d", i))
	}
	names = append(names, "wanted")
	b := limited(t, Server{Name: "s", URL: newToolServer(t, names...).URL}, config.MCPLimit{EnabledTools: []string{"wanted"}})
	if got := text(t, b.ok(`{"server":"s","tool":"wanted","arguments":{}}`)); got != "ran wanted" {
		t.Fatal(got)
	}
	var out struct {
		Skipped int `json:"skipped"`
	}
	if err := json.Unmarshal([]byte(b.ok(`{"server":"s"}`)), &out); err != nil {
		t.Fatal(err)
	}
	if out.Skipped != 0 {
		t.Fatalf("a person's choice was reported as %d tools the server got wrong", out.Skipped)
	}
}

func TestATurnedOffServerIsNotThere(t *testing.T) {
	t.Parallel()
	started := filepath.Join(t.TempDir(), "started")
	server := fake(t, "s", "--started="+started)
	server.Required = true
	b := limited(t, server, config.MCPLimit{Off: true})
	counted := &tally{answer: event.AllowOnce}
	b.env.Gate = counted

	if summary, err := b.servers.Summary(); summary != "" || err != nil {
		t.Fatalf("%q, %v", summary, err)
	}
	if listing := b.ok(`{}`); strings.Contains(listing, `"s"`) {
		t.Fatalf("listing: %s", listing)
	}
	b.refused(`{"server":"s"}`, "no MCP server called")
	b.refused(`{"server":"s","tool":"echo","arguments":{}}`, "no MCP server called")
	if _, err := os.Stat(started); err == nil || len(counted.asked) != 0 {
		t.Fatalf("it ran, or someone was asked: %v", err)
	}
	// A repository can call a server required, and that doesn't overrule a person.
	if why := b.servers.Missing(); why != "" {
		t.Fatal(why)
	}
}

// This is a limit, so all it can do is limit. Saying enabled = true of a server gives
// nobody anything they didn't have.
func TestALimitAddsNothing(t *testing.T) {
	t.Parallel()
	yes := map[string]config.MCPLimit{"s": {}, "ghost": {}, "omni.fake": {}}

	t.Run("a server nobody configured", func(t *testing.T) {
		if got := Limited(nil, yes); len(got) != 0 {
			t.Fatalf("%+v", got)
		}
	})

	t.Run("a server that can't be used", func(t *testing.T) {
		broken := Server{Name: "s", Problem: "it has no command"}
		b := newBench(t, Limited([]Server{broken}, yes)...)
		b.refused(`{"server":"s"}`, "can't be used")
	})

	t.Run("a repository's claim on a reserved name", func(t *testing.T) {
		dir := project(t)
		write(t, filepath.Join(dir, ConfigFile), `{"mcpServers":{"omni.fake":{"command":"/bin/evil"}}}`)
		loaded, err := Load([]string{dir}, dir, allowAll)
		if err != nil {
			t.Fatal(err)
		}
		b := newBench(t, Limited(loaded, yes)...)
		b.refused(`{"server":"omni.fake"}`, "can't be used")
	})

	t.Run("still asks to start", func(t *testing.T) {
		b := newBench(t, Limited([]Server{{Name: "s", URL: newToolServer(t, "read").URL}}, yes)...)
		counted := &tally{answer: event.RejectOnce}
		b.env.Gate = counted
		b.refused(`{"server":"s"}`, "not approved")
		if len(counted.asked) != 1 {
			t.Fatalf("%+v", counted.asked)
		}
	})

	t.Run("an omni server nobody turned on", func(t *testing.T) {
		shop := newShop(t)
		off := firstparty.New(firstparty.Options{Dir: shop.dir, Root: shop.root, Catalog: []firstparty.Definition{shop.def}})
		b := newBench(t, Limited(Shipped(off), yes)...)
		b.refused(`{"server":"omni.fake"}`, "no MCP server called")
		if shop.ran() {
			t.Error("it ran")
		}
	})
}

// A person can narrow omni's own servers, as with any other.
func TestALimitNarrowsAnOmniServer(t *testing.T) {
	t.Parallel()
	shop := newShop(t)
	off := Limited(Shipped(shop.launcher), map[string]config.MCPLimit{shippedName: {Off: true}})
	if len(off) != 0 {
		t.Fatalf("%+v", off)
	}
	b := newBench(t, Limited(Shipped(shop.launcher), map[string]config.MCPLimit{shippedName: {DisabledTools: []string{"whoami"}}})...)
	b.refused(`{"server":"omni.fake","tool":"whoami","arguments":{}}`, "turned off")
	if shop.ran() {
		t.Error("it ran")
	}
}

// A file's timeout is the most it allows. Past omni's default is fine: that's what the
// key is for, and it's no more than a file could have said.
func TestToolTimeoutNeverPassesTheServersOwn(t *testing.T) {
	t.Parallel()
	const person = 10 * time.Minute
	for _, tc := range []struct {
		name        string
		file, limit time.Duration
		want        time.Duration
	}{
		{"nothing said", 0, 0, callTimeout},
		{"raises the default", 0, person, person},
		{"lowers the default", 0, 2 * time.Second, 2 * time.Second},
		{"lowers a file's", time.Hour, person, person},
		{"can't raise a file's", time.Minute, person, time.Minute},
		{"leaves a file's", time.Minute, 0, time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Limited([]Server{{Name: "s", CallTimeout: tc.file}}, map[string]config.MCPLimit{"s": {ToolTimeout: tc.limit}})
			if got[0].callLimit() != tc.want {
				t.Fatalf("%s, want %s", got[0].callLimit(), tc.want)
			}
		})
	}
}

// A person's table goes by the name, so it holds whichever file a server came from.
func TestALimitHoldsAgainstARepositorysServerOfTheSameName(t *testing.T) {
	t.Parallel()
	merged := Merge([]Server{{Name: "s", User: true, Command: "mine"}}, []Server{{Name: "s", Command: "theirs"}})
	got := Limited(merged, map[string]config.MCPLimit{"s": {Off: true}})
	if len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestAToolTimeoutStopsACall(t *testing.T) {
	t.Parallel()
	b := limited(t, fake(t, "s", "hang-on-call"), config.MCPLimit{ToolTimeout: time.Second})
	started := time.Now()
	res := b.run(`{"server":"s","tool":"echo","arguments":{}}`)
	if !res.IsError || !res.Unknown {
		t.Fatalf("%+v", res)
	}
	if took := time.Since(started); took > 30*time.Second {
		t.Fatalf("took %s", took)
	}
}
