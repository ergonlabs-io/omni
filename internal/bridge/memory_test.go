package bridge

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/event"
)

type fakeMemories struct{ wrote []MemoryWrite }

func (f *fakeMemories) Read(context.Context, string) (string, error)   { return "{}", nil }
func (f *fakeMemories) Recall(context.Context, string) (string, error) { return "{}", nil }
func (f *fakeMemories) Write(_ context.Context, _ event.ToolCallID, in MemoryWrite) (string, error) {
	f.wrote = append(f.wrote, in)
	return `{"ok":true}`, nil
}
func (f *fakeMemories) Forget(context.Context, event.ToolCallID, string, string) (string, error) {
	return "{}", nil
}

func memoryClient(t *testing.T, m Memories) *sdk.ClientSession {
	t.Helper()
	client := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), OpenMemory(m), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

// The tools take no scope, project, state or writer: there is nowhere to say another
// project, and a call that says one is refused.
func TestMemoryToolsTakeNoScope(t *testing.T) {
	f := &fakeMemories{}
	session := memoryClient(t, f)
	listed, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
		schema, _ := json.Marshal(tool.InputSchema)
		for _, word := range []string{"scope", "project", "state", "writer", "tainted", "session"} {
			if strings.Contains(string(schema), `"`+word+`"`) {
				t.Errorf("%s takes %q: %s", tool.Name, word, schema)
			}
		}
	}
	slices.Sort(names)
	if strings.Join(names, ",") != "forget,read,recall,write" {
		t.Fatalf("%v", names)
	}
	for _, args := range []map[string]any{
		{"title": "x", "body": "y", "scope": "user"},
		{"title": "x", "body": "y", "project": "prj_other"},
		{"title": "x", "body": "y", "state": "active"},
		{"title": "x", "body": "y", "tainted": false},
	} {
		res, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: ToolMemoryWrite, Arguments: args})
		if err == nil && !res.IsError {
			t.Errorf("%v was taken", args)
		}
	}
	if len(f.wrote) != 0 {
		t.Fatalf("%+v", f.wrote)
	}
	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: ToolMemoryWrite, Arguments: map[string]any{"title": "x", "body": "y"}})
	if err != nil || res.IsError || len(f.wrote) != 1 {
		t.Fatalf("%+v, %v", res, err)
	}
}

type recalls struct {
	fakeMemories
	asked []string
}

func (r *recalls) Recall(_ context.Context, query string) (string, error) {
	r.asked = append(r.asked, query)
	return "{}", nil
}

// recall takes what it looks for as query, or as text, which models send.
func TestRecallTakesTextForQuery(t *testing.T) {
	f := &recalls{}
	session := memoryClient(t, f)
	for _, name := range []string{"query", "text"} {
		res, err := session.CallTool(context.Background(), &sdk.CallToolParams{Name: ToolMemoryRecall, Arguments: map[string]any{name: "deploy"}})
		if err != nil || res.IsError {
			t.Fatalf("%s: %+v, %v", name, res, err)
		}
	}
	if !slices.Equal(f.asked, []string{"deploy", "deploy"}) {
		t.Fatalf("%v", f.asked)
	}
}
