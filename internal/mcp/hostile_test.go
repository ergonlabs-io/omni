package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// answers are what a server can send where a result should be. Nothing here is
// clever: it's every wrong shape that a decoder or a handler might trust.
var answers = []string{
	`null`, `3`, `"x"`, `[]`, `{}`, `true`,
	`{"resultType":"nonsense"}`,
	`{"tools":null}`, `{"tools":[null]}`, `{"tools":[{}]}`, `{"tools":[{"name":null}]}`, `{"tools":[{"name":"t","inputSchema":3}]}`,
	`{"tools":[{"name":"t","inputSchema":{"$ref":"#/x","type":"object"},"outputSchema":{"$ref":"#"}}]}`,
	`{"tools":[{"name":"t","inputSchema":{"type":"object"},"outputSchema":{"allOf":[{"$ref":"#"}]}}]}`,
	`{"tools":[{"name":"t","inputSchema":{},"annotations":3}]}`, `{"nextCursor":3}`,
	`{"content":null}`, `{"content":[null]}`, `{"content":3}`, `{"content":[{}]}`, `{"content":[{"type":"nothing"}]}`,
	`{"content":[{"type":"text"}]}`, `{"content":[{"type":"image","data":3}]}`, `{"content":[{"type":"image","data":"!!"}]}`,
	`{"content":[{"type":"resource"}]}`, `{"content":[{"type":"resource","resource":null}]}`, `{"content":[{"type":"resource","resource":{"blob":"!!"}}]}`,
	`{"content":[{"type":"resource_link"}]}`, `{"structuredContent":null,"content":[]}`, `{"structuredContent":3}`,
	`{"prompts":[null]}`, `{"prompts":[{"name":"p","arguments":[null]}]}`, `{"messages":[null]}`, `{"messages":[{"role":"user"}]}`, `{"messages":[{"content":{"type":"text"}}]}`,
	`{"resources":[null]}`, `{"resourceTemplates":[null]}`, `{"contents":[null]}`, `{"contents":null}`, `{"contents":[{"uri":3}]}`,
	`{"completion":null}`, `{"completion":{"values":null}}`, `{"completion":3}`,
	`{"resultType":"input_required"}`,
	`{"resultType":"input_required","inputRequests":null}`,
	`{"resultType":"input_required","inputRequests":{"q":null}}`,
	`{"resultType":"input_required","inputRequests":{"q":3}}`,
	`{"resultType":"input_required","inputRequests":{"q":{}}}`,
	`{"resultType":"input_required","inputRequests":{"q":{"method":"nothing"}}}`,
	`{"resultType":"input_required","inputRequests":{"q":{"method":"elicitation/create"}}}`,
	`{"resultType":"input_required","inputRequests":{"q":{"method":"elicitation/create","params":null}}}`,
	`{"resultType":"input_required","inputRequests":{"q":{"method":"elicitation/create","params":{"message":"m","requestedSchema":3}}}}`,
	`{"resultType":"input_required","inputRequests":{"q":{"method":"elicitation/create","params":{"mode":"url","message":"m","url":"javascript:alert(1)"}}}}`,
	`{"resultType":"input_required","inputRequests":{"q":{"method":"sampling/createMessage"}}}`,
	`{"resultType":"input_required","inputRequests":{"q":{"method":"sampling/createMessage","params":{"messages":[null],"maxTokens":-1}}}}`,
	`{"resultType":"input_required","inputRequests":{"q":{"method":"sampling/createMessage","params":{"messages":[{"role":"user"}]}}}}`,
	`{"resultType":"input_required","inputRequests":{"q":{"method":"roots/list","params":3}}}`,
	`{"resultType":"task"}`, `{"resultType":"task","taskId":3}`, `{"resultType":"task","taskId":"t"}`, `{"resultType":"task","taskId":"t","status":3}`,
	`{"resultType":"task","taskId":"t","status":"nothing","pollIntervalMs":-5}`,
	`{"resultType":"task","taskId":"t","status":"input_required"}`,
	`{"resultType":"task","taskId":"t","status":"input_required","inputRequests":{"q":null}}`,
	`{"resultType":"task","taskId":"t","status":"input_required","inputRequests":{"q":{"method":"elicitation/create","params":null}}}`,
	`{"resultType":"task","taskId":"t","status":"completed"}`, `{"resultType":"task","taskId":"t","status":"failed"}`,
}

// hostile is a server that behaves until asked for one method, and then says answer.
func hostile(t *testing.T, method, answer string, modern, split bool) *httptest.Server {
	t.Helper()
	version := "2025-06-18"
	if modern {
		version = modernRevision
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(body, &req) != nil || req.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "s")
		result := `{}`
		capabilities := `{"tools":{"listChanged":true},"prompts":{},"resources":{"subscribe":true},"completions":{},"logging":{},"extensions":{"io.modelcontextprotocol/tasks":{}}}`
		switch {
		case req.Method == method:
			result = answer
		case req.Method == "server/discover" && modern:
			result = fmt.Sprintf(`{"resultType":"complete","supportedVersions":[%q],"capabilities":%s,"ttlMs":0,"cacheScope":"private"}`, version, capabilities)
		case req.Method == "server/discover":
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"no"}}`, req.ID)
			return
		case req.Method == "initialize":
			result = fmt.Sprintf(`{"protocolVersion":%q,"capabilities":%s,"serverInfo":{"name":"h","version":"1"}}`, version, capabilities)
		case req.Method == "tools/list":
			result = `{"resultType":"complete","ttlMs":0,"cacheScope":"private","tools":[{"name":"t","inputSchema":{"type":"object"}}]}`
		case req.Method == "prompts/list":
			result = `{"resultType":"complete","ttlMs":0,"cacheScope":"private","prompts":[{"name":"p"}]}`
		case req.Method == "resources/list", req.Method == "resources/templates/list":
			result = `{"resultType":"complete","ttlMs":0,"cacheScope":"private"}`
		case req.Method == "tasks/get":
			result = `{"resultType":"complete","taskId":"t","status":"failed"}`
		}
		out := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, result)
		if split {
			// One message, over as many lines as it has commas, to get past anything
			// that looks at a line at a time.
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\n", strings.ReplaceAll(out, ",", ",\ndata: "))
			return
		}
		fmt.Fprint(w, out)
	}))
}

// All a hostile answer can do is fail its own request. It's a test of whether anything
// on the way trusts one: a panic on any goroutine here would be the daemon's.
func TestHostileAnswersOnlyFailTheirOwnRequest(t *testing.T) {
	// Cleanup, not defer: the parallel subtests below run after this function returns.
	was := settleWait
	t.Cleanup(func() { settleWait = was })
	settleWait = time.Millisecond
	var cases atomic.Int32
	// One subtest per shape and method, side by side: each case has a server and a
	// bench of its own, and nothing is shared between them.
	for _, shape := range []struct{ modern, split bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		modern := shape.modern
		for _, method := range []string{"server/discover", "initialize", "tools/list", "prompts/list", "resources/list", "resources/templates/list",
			"tools/call", "prompts/get", "resources/read", "completion/complete"} {
			t.Run(fmt.Sprintf("%+v/%s", shape, strings.ReplaceAll(method, "/", "_")), func(t *testing.T) {
				t.Parallel()
				for _, answer := range answers {
					name := fmt.Sprintf("%+v/%s/%s", shape, method, answer)
					server := hostile(t, method, answer, modern, shape.split)
					b := newBench(t, Server{Name: "s", URL: server.URL})
					b.env.Gate = gate{answer: event.AllowOnce, response: json.RawMessage(`{"name":"x"}`)}
					for _, input := range []string{
						`{"server":"s"}`,
						`{"server":"s","tool":"t","arguments":{}}`,
						`{"server":"s","prompt":"p"}`,
						`{"server":"s","resource":"file:///a"}`,
						`{"server":"s","prompt":"p","complete":"a","value":"b"}`,
					} {
						cases.Add(1)
						if res, err := b.runCtx(t.Context(), input); err != nil {
							t.Errorf("%s: %s: a Go error, not an answer: %v (%+v)", name, input, err, res)
						}
					}
					if listing := b.ok(`{}`); !strings.Contains(listing, `"servers"`) {
						t.Errorf("%s: listing: %s", name, listing)
					}
					b.servers.Close()
					server.Close()
				}
			})
		}
	}
	t.Cleanup(func() { t.Logf("%d requests", cases.Load()) })
}

// messages are what a server can send without being asked, on a stream it has open.
// The SDK reads these on goroutines of its own, which nothing of omni's can recover,
// so they have to be harmless by the time they arrive.
var messages = []string{
	`{"jsonrpc":"2.0"}`, `null`, `3`, `[]`, `{"jsonrpc":"2.0","method":3}`, `{"jsonrpc":"2.0","id":null,"method":"x"}`,
	`{"jsonrpc":"2.0","id":99,"result":{}}`, `{"jsonrpc":"2.0","id":99,"error":null}`, `{"jsonrpc":"2.0","id":{},"result":{}}`,
	`{"jsonrpc":"2.0","method":"notifications/tools/list_changed","params":3}`,
	`{"jsonrpc":"2.0","method":"notifications/resources/updated","params":null}`,
	`{"jsonrpc":"2.0","method":"notifications/resources/updated","params":{"uri":3}}`,
	`{"jsonrpc":"2.0","method":"notifications/message","params":null}`,
	`{"jsonrpc":"2.0","method":"notifications/message","params":{"level":3,"data":{}}}`,
	`{"jsonrpc":"2.0","method":"notifications/progress","params":null}`,
	`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":{},"progress":"x"}}`,
	`{"jsonrpc":"2.0","method":"notifications/cancelled","params":null}`,
	`{"jsonrpc":"2.0","id":"r","method":"sampling/createMessage"}`,
	`{"jsonrpc":"2.0","id":"r","method":"sampling/createMessage","params":null}`,
	`{"jsonrpc":"2.0","id":"r","method":"sampling/createMessage","params":{"messages":[null]}}`,
	`{"jsonrpc":"2.0","id":"r","method":"sampling/createMessage","params":{"messages":[{"role":"user","content":null}],"maxTokens":3}}`,
	`{"jsonrpc":"2.0","id":"r","method":"sampling/createMessage","params":{"messages":[{"role":"user","content":3}]}}`,
	`{"jsonrpc":"2.0","id":"r","method":"elicitation/create"}`,
	`{"jsonrpc":"2.0","id":"r","method":"elicitation/create","params":null}`,
	`{"jsonrpc":"2.0","id":"r","method":"elicitation/create","params":{"requestedSchema":3}}`,
	`{"jsonrpc":"2.0","id":"r","method":"elicitation/create","params":{"requestedSchema":{"properties":{"a":null}}}}`,
	`{"jsonrpc":"2.0","id":"r","method":"elicitation/create","params":{"mode":"url"}}`,
	`{"jsonrpc":"2.0","id":"r","method":"roots/list","params":3}`,
	`{"jsonrpc":"2.0","id":"r","method":"ping","params":3}`,
	`{"jsonrpc":"2.0","id":"r","method":"nothing"}`,
}

func TestHostileMessagesHarmNothing(t *testing.T) {
	t.Parallel()
	flood := filepath.Join(t.TempDir(), "messages")
	var all strings.Builder
	for _, m := range messages {
		all.WriteString(m + "\n")
	}
	write(t, flood, all.String())
	b := newBench(t, fake(t, "a", "flood="+flood))
	b.ok(`{"server":"a"}`)
	// A server that sends this deserves whatever happens to its call. It's that nothing
	// else happens that this is about: a panic on any goroutine here ends the test.
	b.run(`{"server":"a","tool":"echo","arguments":{"text":"still here"}}`)
	if listing := b.ok(`{}`); !strings.Contains(listing, `"name":"a"`) {
		t.Fatalf("listing: %s", listing)
	}
}

// FuzzWire feeds a connection whatever a server could send, past the handshake. Only
// a panic counts as a failure.
func FuzzWire(f *testing.F) {
	for _, m := range messages {
		f.Add([]byte(m))
	}
	for _, answer := range answers {
		f.Add(fmt.Appendf(nil, `{"jsonrpc":"2.0","id":2,"result":%s}`, answer))
		f.Add(fmt.Appendf(nil, `{"jsonrpc":"2.0","id":3,"result":%s}`, answer))
	}
	f.Fuzz(func(t *testing.T, sent []byte) {
		fromServer, toClient := io.Pipe()
		fromClient, toServer := io.Pipe()
		defer toClient.Close()
		defer fromClient.Close()
		go func() {
			in := bufio.NewScanner(fromClient)
			in.Buffer(make([]byte, 1<<16), 1<<20)
			for in.Scan() {
				var req struct {
					ID     json.RawMessage `json:"id"`
					Method string          `json:"method"`
				}
				if json.Unmarshal(in.Bytes(), &req) != nil || req.ID == nil {
					continue
				}
				if req.Method == "initialize" {
					fmt.Fprintf(toClient, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"f","version":"1"}}}`+"\n", req.ID)
					continue
				}
				toClient.Write(append(bytes.ReplaceAll(sent, []byte("\n"), nil), '\n'))
				fmt.Fprintf(toClient, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"no"}}`+"\n", req.ID)
			}
		}()
		m := New(Options{Folders: func() []event.Folder { return nil }})
		s := &server{Server: Server{Name: "f"}}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		transport := &taskTransport{
			Transport: &sdk.IOTransport{Reader: fromServer, Writer: toServer, MaxLineLength: maxMessage},
			follow:    m.offerTo(s).follow,
			caps:      m.capabilities(),
		}
		c, err := connect(ctx, transport, m.offerTo(s), func() {}, func() error { return nil })
		if err != nil {
			return
		}
		defer c.close()
		_, _ = safely(func() (catalog, error) { return c.list(ctx, func(string) bool { return true }) })
		_, _ = safely(func() (toolResult, error) { return c.callTool(ctx, "t", json.RawMessage(`{}`), "x") })
	})
}

func TestTheFilterLooksAtWholeMessages(t *testing.T) {
	t.Parallel()
	for raw, keep := range map[string]bool{
		`{"jsonrpc":"2.0","method":"sampling/createMessage","id":1,"params":{"messages":[null]}}`:            false,
		`{"jsonrpc":"2.0","method":"sampling/createMessage","id":1,"params":{"messages":[{"role":"user"}]}}`: true,
		`{"jsonrpc":"2.0","method":"notifications/message","params":null}`:                                   false,
		`{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}`:                                      true,
		`{"jsonrpc":"2.0","id":1,"result":{"content":[],"note":null}}`:                                       true,
		`{"jsonrpc":"2.0","id":1,"result":{"inputRequests":{"q":{"method":"roots/list"}}}}`:                  true,
		`not json`: true,
	} {
		if _, got := harmless([]byte(raw)); got != keep {
			t.Errorf("%s: %v", raw, got)
		}
	}
	out, keep := harmless([]byte(`{"jsonrpc":"2.0","id":7,"result":{"inputRequests":{"q":{"method":"sampling/createMessage","params":{"messages":[null]}}}}}`))
	if !keep || !strings.Contains(string(out), `"error"`) || !strings.Contains(string(out), `"id":7`) || strings.Contains(string(out), "inputRequests") {
		t.Fatalf("replaced with: %s", out)
	}
	deep := strings.Repeat(`{"a":`, 20000) + "1" + strings.Repeat("}", 20000)
	if !hasNull([]byte(deep)) {
		t.Fatal("JSON too deep to read should count")
	}
}

// exposed gives up each connection as it's made, for a test to end from underneath
// whoever is using it.
type exposed struct {
	sdk.Transport
	conns chan sdk.Connection
}

func (e exposed) Connect(ctx context.Context) (sdk.Connection, error) {
	c, err := e.Transport.Connect(ctx)
	if err == nil {
		e.conns <- c
	}
	return c, err
}

// slowClose is a transport that takes its time closing, which holds open the moment
// between a call failing and the connection being over.
type slowClose struct {
	sdk.Transport
	wait time.Duration
}

func (s slowClose) Connect(ctx context.Context) (sdk.Connection, error) {
	c, err := s.Transport.Connect(ctx)
	return slowConn{c, s.wait}, err
}

type slowConn struct {
	sdk.Connection
	wait time.Duration
}

func (c slowConn) Close() error {
	// sleep: a slow close is what slowConn is
	time.Sleep(c.wait)
	return c.Connection.Close()
}

// A connection that dies with a call on it has to be known to be dead by the time the
// call returns. Otherwise the next use is answered from a catalog of a server that's
// gone, the model hears it's running, and coming back skips the approval that
// starting again takes.
func TestAConnectionThatDiedIsKnownToHaveByTheNextUse(t *testing.T) {
	t.Parallel()
	server := sdk.NewServer(&sdk.Implementation{Name: "dying", Version: "1"}, nil)
	serverSide := make(chan sdk.Connection, 1)
	server.AddTool(&sdk.Tool{Name: "die", InputSchema: map[string]any{"type": "object"}},
		func(ctx context.Context, _ *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			// The wire itself, as a session closing only waits for this handler.
			if err := (<-serverSide).Close(); err != nil {
				return nil, err
			}
			<-ctx.Done()
			return nil, ctx.Err()
		})
	s := Server{Name: "s", Command: "unused", dial: func() sdk.Transport {
		client, far := sdk.NewInMemoryTransports()
		go func() { _, _ = server.Connect(context.Background(), exposed{far, serverSide}, nil) }()
		return slowClose{client, 300 * time.Millisecond}
	}}
	b := newBench(t, s)
	b.ok(`{"server":"s"}`)
	if res := b.run(`{"server":"s","tool":"die","arguments":{}}`); !res.Unknown {
		t.Fatalf("result: %+v, %s", res, res.Output)
	}
	if listing := b.ok(`{}`); strings.Contains(listing, `"running"`) {
		t.Fatalf("a dead server is listed as running: %s", listing)
	}
	asked := len(b.log.requests())
	b.ok(`{"server":"s"}`)
	if len(b.log.requests()) != asked+1 {
		t.Fatal("came back without asking")
	}
}

// A panic that gets as far as a goroutine of omni's stops there.
func TestSafelyCatchesAPanic(t *testing.T) {
	t.Parallel()
	_, err := safely(func() (int, error) { panic("a decoder fell over") })
	var c crashed
	if !errors.As(err, &c) || !strings.Contains(err.Error(), "a decoder fell over") {
		t.Fatalf("err = %v", err)
	}
}

// A server can only ask while it's being used, and only in a form a person can answer.
func TestElicitationNeedsACallAndAPerson(t *testing.T) {
	t.Parallel()
	form := func() *sdk.ElicitRequest {
		return &sdk.ElicitRequest{Params: &sdk.ElicitParams{Message: "Which one?", RequestedSchema: map[string]any{"type": "object"}}}
	}
	b := newBench(t)
	s := &server{Server: Server{Name: "s"}}
	if got, err := b.servers.elicit(s, form()); err != nil || got.Action != "decline" {
		t.Fatalf("with no call: %+v, %v", got, err)
	}

	b.env.Gate = nil
	s.active = &inCall{ctx: t.Context(), call: tools.Call{ID: "c"}, env: b.env}
	if got, err := b.servers.elicit(s, form()); err != nil || got.Action != "decline" {
		t.Fatalf("with nobody to ask: %+v, %v", got, err)
	}

	b.env.Gate = gate{answer: event.AllowOnce}
	s.active = &inCall{ctx: t.Context(), call: tools.Call{ID: "c"}, env: b.env}
	url := &sdk.ElicitRequest{Params: &sdk.ElicitParams{Mode: "url", Message: "Go here", URL: "https://example.com"}}
	if got, err := b.servers.elicit(s, url); err != nil || got.Action != "decline" {
		t.Fatalf("a form that sends a person elsewhere: %+v, %v", got, err)
	}
	if reqs := b.log.requests(); len(reqs) != 0 {
		t.Fatalf("a person was asked: %+v", reqs)
	}
}

// A server's log goes on the session's, so it can't be allowed to fill it.
func TestALoudServerStopsBeingHeard(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	s := &server{Server: Server{Name: "s"}, conn: &connection{client: &client{gone: make(chan struct{}), closer: func() {}}}}
	s.recent = &inCall{ctx: t.Context(), call: tools.Call{ID: "c"}, env: b.env}
	for range maxLogNotices + 50 {
		b.servers.logged(s, &sdk.LoggingMessageParams{Level: "info", Data: "again"})
	}
	if got := strings.Count(b.log.notices(NoticeLog), "\n") + 1; got != maxLogNotices {
		t.Fatalf("%d notices", got)
	}
}

// A server can't write the stamp: what it sent under that name is replaced, and the
// form's own order is what comes out. Nothing else in the request changes.
func TestAFormsOrderIsStampedByOmni(t *testing.T) {
	t.Parallel()
	form := `{"_meta":{"other":1,"io.ergonlabs.omni/fieldOrder":["a","ghost"]},"message":"Which?","requestedSchema":{"type":"object","properties":{"b":{"type":"string"},"a":{"type":"string"}}}}`
	for name, sent := range map[string]string{
		"request": `{"jsonrpc":"2.0","id":1,"method":"elicitation/create","params":` + form + `}`,
		"input":   `{"jsonrpc":"2.0","id":1,"result":{"resultType":"input_required","inputRequests":{"q":{"method":"elicitation/create","params":` + form + `}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			out, keep := harmless([]byte(sent))
			if !keep {
				t.Fatal("dropped")
			}
			var m struct {
				Params *sdk.ElicitParams `json:"params"`
				Result struct {
					InputRequests sdk.InputRequestMap `json:"inputRequests"`
				} `json:"result"`
			}
			if err := json.Unmarshal(out, &m); err != nil {
				t.Fatalf("%s: %v", out, err)
			}
			params := m.Params
			if name == "input" {
				params = m.Result.InputRequests["q"].(*sdk.ElicitParams)
			}
			if got := fieldOrder(params); !slices.Equal(got, []string{"b", "a"}) {
				t.Fatalf("%s: order %q", out, got)
			}
			if params.Meta["other"] != float64(1) || params.Message != "Which?" {
				t.Fatalf("%s: changed", out)
			}
		})
	}
}

// Whatever the stamp says, it can't put anything before a person that the secret check
// didn't read, or leave a field out.
func TestAStampOnlyEverOrders(t *testing.T) {
	t.Parallel()
	schema := map[string]any{"properties": map[string]any{"a": map[string]any{}, "b": map[string]any{}, "c": map[string]any{}}}
	for _, listed := range []any{
		[]any{"ghost", "your password", "c", "c", 7, map[string]any{}, "a"},
		"c,a",
		nil,
	} {
		params := &sdk.ElicitParams{Meta: sdk.Meta{fieldOrderKey: listed}, RequestedSchema: schema}
		want := []string{"c", "a", "b"}
		if _, ok := listed.([]any); !ok {
			want = []string{"a", "b", "c"}
		}
		if got := fieldOrder(params); !slices.Equal(got, want) {
			t.Fatalf("%v: %q, want %q", listed, got, want)
		}
	}
	if got := fieldOrder(&sdk.ElicitParams{RequestedSchema: "not a form"}); got != nil {
		t.Fatalf("no fields: %q", got)
	}
}

// Stamping comes after the filter's checks, and doesn't change what they're told.
func TestStampingLeavesTheFilterAlone(t *testing.T) {
	t.Parallel()
	for _, sent := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"elicitation/create"}`,
		`{"jsonrpc":"2.0","id":1,"method":"elicitation/create","params":[]}`,
		`{"jsonrpc":"2.0","id":1,"method":"elicitation/create","params":{"requestedSchema":null}}`,
		`{"jsonrpc":"2.0","id":1,"method":"elicitation/create","params":{"_meta":{"io.ergonlabs.omni/fieldOrder":null}}}`,
	} {
		if out, keep := harmless([]byte(sent)); keep {
			t.Fatalf("%s came through as %s", sent, out)
		}
	}
	// What can't be a form is left as it came, for the SDK to refuse.
	for _, sent := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"elicitation/create","params":{"_meta":3}}`,
		`{"jsonrpc":"2.0","id":1,"method":"elicitation/create","params":{"requestedSchema":"form"}}`,
	} {
		var message struct {
			Params json.RawMessage `json:"params"`
		}
		out, keep := harmless([]byte(sent))
		if err := json.Unmarshal(out, &message); err != nil || !keep || !strings.Contains(sent, string(message.Params)) {
			t.Fatalf("%s came through as %s", sent, out)
		}
	}
	// With nothing to list there's still no null for a task's check to find.
	out, _ := harmless([]byte(`{"jsonrpc":"2.0","id":1,"method":"elicitation/create","params":{"message":"Sure?"}}`))
	var message struct {
		Params json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(out, &message); err != nil || hasNull(message.Params) {
		t.Fatalf("%s: %v", out, err)
	}
}

// server-everything asks for roots this way, as the spec allows, and the SDK can't read it.
func TestAnInputRequestCanComeWithoutParams(t *testing.T) {
	t.Parallel()
	raw := `{"jsonrpc":"2.0","id":1,"result":{"resultType":"input_required","requestState":"s","inputRequests":{"roots":{"method":"roots/list"}}}}`
	out, keep := harmless([]byte(raw))
	if !keep {
		t.Fatal("dropped")
	}
	var m struct {
		Result sdk.CallToolResult `json:"result"`
	}
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	if _, ok := m.Result.InputRequests["roots"].(*sdk.ListRootsParams); !ok {
		t.Fatalf("%s: %#v", out, m.Result.InputRequests)
	}

	for _, sent := range []string{
		`{"jsonrpc":"2.0","id":1,"result":{"inputRequests":{"q":{"method":"elicitation/create"}}}}`,
		`{"jsonrpc":"2.0","id":1,"result":{"inputRequests":{"q":{"method":"roots/list","params":null}}}}`,
	} {
		out, keep := harmless([]byte(sent))
		if !keep || !strings.Contains(string(out), `"error"`) {
			t.Fatalf("%s came through as %s", sent, out)
		}
	}
}
