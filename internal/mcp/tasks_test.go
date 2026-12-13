package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

const taskFlag = "--mcp-task-server"

// taskServer is a modern server that does its work as tasks. The SDK has no server
// side for them, so this one is by hand, and it refuses what a real one would.
type taskServer struct {
	mu        sync.Mutex
	polls     int
	answer    string
	cancelled bool
	meta      bool // omni's own requests carried what they must
	began     time.Time
}

func (s *taskServer) handle(raw []byte) []byte {
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name           string                     `json:"name"`
			TaskID         string                     `json:"taskId"`
			InputResponses map[string]json.RawMessage `json:"inputResponses"`
			Meta           map[string]any             `json:"_meta"`
		} `json:"params"`
	}
	if json.Unmarshal(raw, &req) != nil || req.ID == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	result := func(fields map[string]any) []byte {
		if _, ok := fields["resultType"]; !ok {
			fields["resultType"] = "complete"
		}
		return mustJSON(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": fields})
	}
	handle := func(id string) []byte {
		return result(map[string]any{"resultType": "task", "taskId": id, "status": "working", "pollIntervalMs": 1,
			"createdAt": "2026-10-30T00:00:00Z", "lastUpdatedAt": "2026-10-30T00:00:00Z", "ttlMs": nil})
	}
	if strings.HasPrefix(req.Method, "tasks/") {
		caps, _ := req.Params.Meta["io.modelcontextprotocol/clientCapabilities"].(map[string]any)
		extensions, _ := caps["extensions"].(map[string]any)
		_, declared := extensions[tasksExtension]
		if req.Params.Meta["io.modelcontextprotocol/protocolVersion"] != modernRevision || !declared {
			return mustJSON(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32602, "message": "no _meta"}})
		}
		s.meta = true
	}
	switch req.Method {
	case "server/discover":
		return result(map[string]any{"supportedVersions": []string{modernRevision}, "ttlMs": 0, "cacheScope": "private",
			"capabilities": map[string]any{"tools": map[string]any{}, "extensions": map[string]any{tasksExtension: map[string]any{}}}})
	case "subscriptions/listen":
		return nil
	case "tools/list":
		var tools []any
		for _, name := range []string{"long", "asking", "failing", "stuck", "unhurried"} {
			tools = append(tools, map[string]any{"name": name, "inputSchema": map[string]any{"type": "object"}})
		}
		return result(map[string]any{"tools": tools, "ttlMs": 0, "cacheScope": "private"})
	case "tools/call":
		return handle(req.Params.Name)
	case "tasks/update":
		s.answer = string(req.Params.InputResponses["q"])
		return result(map[string]any{})
	case "tasks/cancel":
		s.cancelled = true
		return result(map[string]any{})
	case "tasks/get":
		s.polls++
		state := map[string]any{"taskId": req.Params.TaskID, "status": "working", "pollIntervalMs": 1}
		done := func(text string) {
			state["status"] = "completed"
			state["result"] = map[string]any{"resultType": "complete", "content": []any{map[string]any{"type": "text", "text": text}}}
		}
		switch req.Params.TaskID {
		case "unhurried":
			if s.began.IsZero() {
				s.began = time.Now()
			}
			if time.Since(s.began) > 500*time.Millisecond {
				done("worth the wait")
			}
		case "long":
			if s.polls > 2 {
				done("finished by task")
			}
		case "asking":
			switch {
			case s.answer != "":
				done(s.answer)
			default:
				state["status"] = "input_required"
				state["inputRequests"] = map[string]any{"q": map[string]any{"method": "elicitation/create", "params": map[string]any{
					"message": "Which one?", "requestedSchema": json.RawMessage(`{"type":"object","properties":{"zebra":{"type":"string"},"name":{"type":"string"}}}`),
				}}}
			}
		case "failing":
			state["status"] = "failed"
			state["error"] = map[string]any{"code": -32000, "message": "it fell over"}
		}
		return result(state)
	}
	return mustJSON(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32601, "message": "unknown"}})
}

func serveTasks() {
	s := &taskServer{}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 1<<20)
	for in.Scan() {
		if out := s.handle(in.Bytes()); out != nil {
			os.Stdout.Write(append(out, '\n'))
		}
	}
}

// serveHTTP is the same server over Streamable HTTP, answering in one of its two ways.
func (s *taskServer) serveHTTP(stream bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		body := make([]byte, 1<<20)
		n, _ := r.Body.Read(body)
		// As strict as the reference servers: a task's ID has to be in a header too.
		var sent struct {
			Params struct {
				TaskID string `json:"taskId"`
			} `json:"params"`
		}
		if json.Unmarshal(body[:n], &sent) == nil && sent.Params.TaskID != "" && sent.Params.TaskID != r.Header.Get("Mcp-Name") {
			http.Error(w, "the request headers and body disagree", http.StatusBadRequest)
			return
		}
		out := s.handle(body[:n])
		if out == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\n", out)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(out)
	}
}

func eachTaskTransport(t *testing.T, check func(t *testing.T, b *bench, server *taskServer)) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("http stream=%v", stream), func(t *testing.T) {
			server := &taskServer{}
			web := httptest.NewServer(server.serveHTTP(stream))
			defer web.Close()
			b := newBench(t, Server{Name: "s", URL: web.URL})
			defer b.servers.Close()
			b.ok(`{"server":"s"}`)
			check(t, b, server)
		})
	}
	t.Run("stdio", func(t *testing.T) {
		s := fake(t, "s")
		s.Args = []string{taskFlag}
		b := newBench(t, s)
		b.ok(`{"server":"s"}`)
		check(t, b, nil)
	})
}

func TestTasksRunToTheirResult(t *testing.T) {
	t.Parallel()
	eachTaskTransport(t, func(t *testing.T, b *bench, server *taskServer) {
		if got := text(t, b.ok(`{"server":"s","tool":"long","arguments":{}}`)); got != "finished by task" {
			t.Fatalf("output: %q", got)
		}
		if server != nil && !server.meta {
			t.Fatal("no request reached the server")
		}
		if got := b.log.last().Status; got != event.ToolCompleted {
			t.Fatalf("status: %s", got)
		}
	})
}

// What a task asks goes where everything a server asks goes.
func TestTasksAskThroughTheGate(t *testing.T) {
	t.Parallel()
	eachTaskTransport(t, func(t *testing.T, b *bench, _ *taskServer) {
		b.env.Gate = gate{answer: event.AllowOnce, response: json.RawMessage(`{"name":"Ada"}`)}
		got := text(t, b.ok(`{"server":"s","tool":"asking","arguments":{}}`))
		if !strings.Contains(got, `"Ada"`) || !strings.Contains(got, `accept`) {
			t.Fatalf("output: %q", got)
		}
		reqs := b.log.requests()
		r := reqs[len(reqs)-1]
		if r.Subject.Source != "mcp:s" || r.ReasonCode != event.ReasonMCPElicitation {
			t.Fatalf("request: %+v", r)
		}
		if want := []string{"zebra", "name"}; !slices.Equal(r.Subject.FieldOrder, want) {
			t.Fatalf("order: %q, want %q", r.Subject.FieldOrder, want)
		}
	})
}

func TestAFailedTaskIsTheServersAnswer(t *testing.T) {
	t.Parallel()
	eachTaskTransport(t, func(t *testing.T, b *bench, _ *taskServer) {
		res := b.run(`{"server":"s","tool":"failing","arguments":{}}`)
		if res.Unknown || !res.IsError || !strings.Contains(string(res.Output), "it fell over") {
			t.Fatalf("result: %+v, %s", res, res.Output)
		}
	})
}

func TestStoppingACallCancelsItsTask(t *testing.T) {
	t.Parallel()
	server := &taskServer{}
	web := httptest.NewServer(server.serveHTTP(false))
	defer web.Close()
	b := newBench(t, Server{Name: "s", URL: web.URL})
	defer b.servers.Close()
	b.ok(`{"server":"s"}`)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	res, err := b.runCtx(ctx, `{"server":"s","tool":"stuck","arguments":{}}`)
	if err != nil || !res.Unknown {
		t.Fatalf("result: %+v, %v", res, err)
	}
	waitFor(t, "the cancel", func() bool {
		server.mu.Lock()
		defer server.mu.Unlock()
		return server.cancelled
	})
}

// A task's limit is its own, not a request's: outlasting one is what tasks are for.
func TestATaskOutlastsARequestsLimit(t *testing.T) {
	t.Parallel()
	server := &taskServer{}
	web := httptest.NewServer(server.serveHTTP(false))
	defer web.Close()
	b := newBench(t, Server{Name: "s", URL: web.URL, CallTimeout: 150 * time.Millisecond})
	defer b.servers.Close()
	b.ok(`{"server":"s"}`)
	if got := text(t, b.ok(`{"server":"s","tool":"unhurried","arguments":{}}`)); got != "worth the wait" {
		t.Fatalf("output: %q", got)
	}
}

func TestNothingElseLooksLikeATask(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"\"task\""}]}}`,
		`{"jsonrpc":"2.0","id":1,"result":{"resultType":"task"}}`,
		`{"jsonrpc":"2.0","result":{"resultType":"task","taskId":"t"}}`,
		`not json "task"`,
	} {
		if _, _, ok := handleIn([]byte(raw)); ok {
			t.Errorf("%s read as a handle", raw)
		}
	}
	if _, got, ok := handleIn([]byte(`{"jsonrpc":"2.0","id":1,"result":{"resultType":"task","taskId":"t","status":"working"}}`)); !ok || got.ID != "t" {
		t.Fatalf("a handle: %+v, %v", got, ok)
	}
}
