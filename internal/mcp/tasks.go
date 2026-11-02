package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The tasks extension lets a server answer a request with a handle and finish it
// later. The SDK doesn't know it, and doesn't need to: it sees a request that took a
// while. What's here stands between it and the wire, and turns a handle back into
// the result by polling for it, in the one revision that has this extension.
const (
	tasksExtension = "io.modelcontextprotocol/tasks"
	modernRevision = "2026-07-28"

	minTaskPoll     = 200 * time.Millisecond
	defaultTaskPoll = time.Second
	maxTaskPoll     = 30 * time.Second
	// maxTaskTime is how long omni follows one task. A task is for what doesn't fit
	// a request, so it isn't held to a request's limit.
	maxTaskTime = time.Hour
	// maxTaskAsks bounds how often a task can stop to ask for something.
	maxTaskAsks = 20

	cancelWait = 2 * time.Second
	ownID      = "omni-task-" // marks a request that isn't the SDK's
)

// task is the state of a task on the wire.
type task struct {
	ID            string                     `json:"taskId"`
	Status        string                     `json:"status"`
	PollMs        int64                      `json:"pollIntervalMs"`
	InputRequests map[string]json.RawMessage `json:"inputRequests"`
	Result        json.RawMessage            `json:"result"`
	Error         *jsonrpc.Error             `json:"error"`
	ResultType    string                     `json:"resultType"`
}

// handleIn reads a whole message for a task handle. Anything else isn't one.
func handleIn(raw []byte) (id json.RawMessage, t task, ok bool) {
	if !bytes.Contains(raw, []byte(`"task"`)) {
		return nil, task{}, false
	}
	var m struct {
		ID     json.RawMessage `json:"id"`
		Result json.RawMessage `json:"result"`
	}
	if json.Unmarshal(raw, &m) != nil || len(m.ID) == 0 {
		return nil, task{}, false
	}
	t, ok = handleOf(m.Result)
	return m.ID, t, ok
}

// handleOf reads a result for a task handle.
func handleOf(result []byte) (task, bool) {
	var t task
	if !bytes.Contains(result, []byte(`"task"`)) || json.Unmarshal(result, &t) != nil || t.ResultType != "task" || t.ID == "" {
		return task{}, false
	}
	return t, true
}

// follower sees a task through. rpc is how a request gets to this server outside the
// SDK. A task holds nothing back from the approval gate: what it asks goes the same
// way as what a call asks.
type follower struct {
	m   *Servers
	s   *server
	rpc func(ctx context.Context, method string, params map[string]any) (json.RawMessage, error)
}

// finish polls a task to its end and returns the response the request would have had.
func (f follower) finish(ctx context.Context, id json.RawMessage, t task) ([]byte, error) {
	if active := f.m.current(f.s); active != nil {
		active.pause() // the request's limit stops here
		defer active.resume()
	}
	ctx, stop := context.WithTimeout(ctx, maxTaskTime)
	defer stop()
	for asks := 0; ; {
		switch t.Status {
		case "completed":
			if len(t.Result) == 0 {
				return nil, errors.New("the task finished with no result")
			}
			return json.Marshal(struct {
				JSONRPC string          `json:"jsonrpc"`
				ID      json.RawMessage `json:"id"`
				Result  json.RawMessage `json:"result"`
			}{"2.0", id, t.Result})
		case "failed", "cancelled":
			failure := t.Error
			if failure == nil {
				failure = &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "the task was " + t.Status}
			}
			return json.Marshal(struct {
				JSONRPC string          `json:"jsonrpc"`
				ID      json.RawMessage `json:"id"`
				Error   *jsonrpc.Error  `json:"error"`
			}{"2.0", id, failure})
		case "input_required":
			if asks++; asks > maxTaskAsks {
				f.cancel(t.ID)
				return nil, errors.New("the task kept asking for input")
			}
			if err := f.answer(ctx, t); err != nil {
				f.cancel(t.ID)
				return nil, err
			}
		}
		select {
		case <-ctx.Done():
			f.cancel(t.ID)
			return nil, ctx.Err()
		case <-time.After(pollGap(t.PollMs)):
		}
		raw, err := f.rpc(ctx, "tasks/get", map[string]any{"taskId": t.ID})
		if err != nil {
			if ctx.Err() != nil {
				f.cancel(t.ID)
			}
			return nil, err
		}
		id2 := t.ID
		t = task{}
		if err := json.Unmarshal(raw, &t); err != nil {
			return nil, fmt.Errorf("the task's state can't be read: %w", err)
		}
		if t.ID == "" {
			t.ID = id2
		}
	}
}

func pollGap(ms int64) time.Duration {
	if ms <= 0 {
		return defaultTaskPoll
	}
	return min(max(time.Duration(ms)*time.Millisecond, minTaskPoll), maxTaskPoll)
}

// cancel tells a server a task isn't wanted. Stopping it is up to the server.
func (f follower) cancel(id string) {
	ctx, stop := context.WithTimeout(context.Background(), cancelWait)
	defer stop()
	_, _ = f.rpc(ctx, "tasks/cancel", map[string]any{"taskId": id})
}

// answer takes what a task wants through the same handlers as a call.
func (f follower) answer(ctx context.Context, t task) error {
	responses := map[string]any{}
	for key, raw := range t.InputRequests {
		if hasNull(raw) {
			return errors.New("the task's request for input was malformed")
		}
		var request struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(raw, &request); err != nil {
			return err
		}
		switch request.Method {
		case "elicitation/create":
			var params sdk.ElicitParams
			if err := json.Unmarshal(request.Params, &params); err != nil {
				return err
			}
			res, err := f.m.elicit(f.s, &sdk.ElicitRequest{Params: &params})
			if err != nil {
				return err
			}
			responses[key] = res
		case "sampling/createMessage":
			var params sdk.CreateMessageParams
			if err := json.Unmarshal(request.Params, &params); err != nil {
				return err
			}
			res, err := f.m.sample(f.s, &sdk.CreateMessageRequest{Params: &params})
			if err != nil {
				return err
			}
			responses[key] = res
		case "roots/list":
			responses[key] = &sdk.ListRootsResult{Roots: f.m.roots()}
		default:
			return fmt.Errorf("the task asked for %s", cut(request.Method, 40))
		}
	}
	_, err := f.rpc(ctx, "tasks/update", map[string]any{"taskId": t.ID, "inputResponses": responses})
	return err
}

// requestMeta is what every modern request has to carry. omni's own have nothing to
// declare but the extension they belong to.
func requestMeta(caps *sdk.ClientCapabilities) map[string]any {
	return map[string]any{
		sdk.MetaKeyProtocolVersion:    modernRevision,
		sdk.MetaKeyClientInfo:         sdk.Implementation{Name: "omni", Version: "1"},
		sdk.MetaKeyClientCapabilities: caps,
	}
}

// httpTasks makes task requests over HTTP. A modern server has no sessions, so each
// is a POST of its own, through the same guard as everything else.
func httpTasks(client *http.Client, url string, caps *sdk.ClientCapabilities) requester {
	var nextID sync.Mutex
	id := 0
	return func(ctx context.Context, method string, params map[string]any) (json.RawMessage, error) {
		nextID.Lock()
		id++
		number := id
		nextID.Unlock()
		params["_meta"] = requestMeta(caps)
		body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": ownID + strconv.Itoa(number), "method": method, "params": params})
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", modernRevision)
		req.Header.Set("Mcp-Method", method)
		if task, ok := params["taskId"].(string); ok {
			req.Header.Set("Mcp-Name", task) // every task method mirrors this, and a strict server checks
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			text, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
			return nil, fmt.Errorf("the server answered %s: %s", resp.Status, cut(strings.TrimSpace(string(text)), maxLogText))
		}
		return lastResult(resp)
	}
}

// lastResult reads the one response to a request, on whichever way it came back.
func lastResult(resp *http.Response) (json.RawMessage, error) {
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); kind == "text/event-stream" {
		var last []byte
		for line := range strings.SplitSeq(string(data), "\n") {
			if text, ok := strings.CutPrefix(strings.TrimSuffix(line, "\r"), "data:"); ok {
				last = []byte(strings.TrimSpace(text))
			}
		}
		data = last
	}
	return resultOf(data)
}

func resultOf(data []byte) (json.RawMessage, error) {
	var m struct {
		Result json.RawMessage `json:"result"`
		Error  *jsonrpc.Error  `json:"error"`
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("the server's answer can't be read: %w", err)
	}
	if m.Error != nil {
		return nil, m.Error
	}
	return m.Result, nil
}

// taskTransport does the same for stdio, where there's one stream and a connection
// that can be wrapped.
type taskTransport struct {
	sdk.Transport
	follow func(rpc requester) follower
	caps   *sdk.ClientCapabilities
}

// requester sends a request of omni's own.
type requester = func(ctx context.Context, method string, params map[string]any) (json.RawMessage, error)

func (t *taskTransport) Connect(ctx context.Context) (sdk.Connection, error) {
	inner, err := t.Transport.Connect(ctx)
	if err != nil {
		return nil, err
	}
	c := &taskConn{Connection: inner, caps: t.caps, out: make(chan incoming), done: make(chan struct{}), waiting: map[string]chan incoming{}}
	c.follow = t.follow(c.rpc)
	go c.pump()
	return c, nil
}

type incoming struct {
	m   jsonrpc.Message
	err error
}

// taskConn picks replies to omni's own requests out of a connection, and holds a
// handle back until its task is over. One goroutine does all the reading, because
// polling depends on replies arriving while a response is held.
type taskConn struct {
	sdk.Connection
	follow follower
	caps   *sdk.ClientCapabilities
	out    chan incoming
	done   chan struct{}
	once   sync.Once

	mu      sync.Mutex
	next    int
	waiting map[string]chan incoming
}

func (c *taskConn) Close() error {
	c.once.Do(func() { close(c.done) })
	return c.Connection.Close()
}

func (c *taskConn) Read(ctx context.Context) (jsonrpc.Message, error) {
	select {
	case got := <-c.out:
		return got.m, got.err
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.done:
		return nil, io.EOF
	}
}

func (c *taskConn) deliver(got incoming) {
	select {
	case c.out <- got:
	case <-c.done:
	}
}

func (c *taskConn) pump() {
	for {
		m, err := c.Connection.Read(context.Background())
		if err != nil {
			c.deliver(incoming{nil, err})
			return
		}
		m, keep := clean(m)
		if !keep {
			continue
		}
		resp, ok := m.(*jsonrpc.Response)
		if !ok {
			c.deliver(incoming{m, nil})
			continue
		}
		if key, ok := resp.ID.Raw().(string); ok && strings.HasPrefix(key, ownID) {
			c.mu.Lock()
			reply := c.waiting[key]
			delete(c.waiting, key)
			c.mu.Unlock()
			if reply != nil {
				reply <- incoming{m, nil}
			}
			continue
		}
		if handle, ok := handleOf(resp.Result); ok {
			go c.finish(resp, handle)
			continue
		}
		c.deliver(incoming{m, nil})
	}
}

// clean puts a message through the filter. The wire on stdio is the SDK's own reader,
// which takes JSON however it's laid out, so here is the first place to see one whole.
func clean(m jsonrpc.Message) (jsonrpc.Message, bool) {
	raw, err := jsonrpc.EncodeMessage(m)
	if err != nil {
		return nil, false
	}
	out, keep := harmless(raw)
	if !keep {
		return nil, false
	}
	if bytes.Equal(out, raw) {
		return m, true
	}
	m, err = jsonrpc.DecodeMessage(out)
	return m, err == nil
}

// finish sees a held response's task through, and lets it go. The call waiting for it
// is the one in progress, and if it has gone, so has the task's reason to continue.
func (c *taskConn) finish(resp *jsonrpc.Response, handle task) {
	ctx := context.Background()
	if active := c.follow.m.current(c.follow.s); active != nil {
		ctx = active.ctx
	}
	id, err := json.Marshal(resp.ID.Raw())
	if err != nil {
		return
	}
	final, err := safely(func() ([]byte, error) { return c.follow.finish(ctx, id, handle) })
	if err != nil {
		final, _ = json.Marshal(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id),
			"error": &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: err.Error()}})
	}
	message, err := jsonrpc.DecodeMessage(final)
	if err != nil {
		return
	}
	c.deliver(incoming{message, nil})
}

func (c *taskConn) rpc(ctx context.Context, method string, params map[string]any) (json.RawMessage, error) {
	c.mu.Lock()
	c.next++
	key := ownID + strconv.Itoa(c.next)
	reply := make(chan incoming, 1)
	c.waiting[key] = reply
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.waiting, key)
		c.mu.Unlock()
	}()
	id, err := jsonrpc.MakeID(key)
	if err != nil {
		return nil, err
	}
	params["_meta"] = requestMeta(c.caps)
	body, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	if err := c.Connection.Write(ctx, &jsonrpc.Request{ID: id, Method: method, Params: body}); err != nil {
		return nil, err
	}
	select {
	case got := <-reply:
		resp := got.m.(*jsonrpc.Response)
		if resp.Error != nil {
			return nil, resp.Error
		}
		return resp.Result, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.done:
		return nil, io.EOF
	}
}
