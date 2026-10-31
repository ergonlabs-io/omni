package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"
)

const (
	// protocolVersion is what omni asks for. A server can answer with any of
	// knownVersions, which differ only in what omni doesn't use.
	protocolVersion = "2025-06-18"

	// maxMessage bounds one message from a server, and maxCatalogPages and
	// maxTools what a server can make omni keep.
	maxMessage      = 16 << 20
	maxCatalogPages = 50
	maxTools        = 2000
	// maxToolBytes is the largest definition kept. One too big to read back in a
	// result is no use to a model.
	maxToolBytes = 64 << 10

	cancelWait = 2 * time.Second
)

var knownVersions = []string{"2024-11-05", "2025-03-26", protocolVersion, "2025-11-25"}

const (
	codeMethodNotFound = -32601
)

// transport carries JSON-RPC messages. It hands what arrives to the client's
// deliver, and says so through its fail if the connection is lost.
type transport interface {
	// send sends one message. over says nothing more can come in answer to it, so a
	// request with no reply by then isn't going to get one.
	send(ctx context.Context, body []byte) (over bool, err error)
	close()
}

// client is an MCP connection. A server is an untrusted party to it: it can answer
// what it was asked, and nothing it volunteers is acted on.
type client struct {
	t transport

	mu      sync.Mutex
	nextID  int64
	waiting map[int64]chan message
	failed  error
	gone    chan struct{}
}

// message is any JSON-RPC message, which fields tell apart.
type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  any             `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// rpcError is a server's refusal. Having one means the server read the request and
// answered it.
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return e.Message }

func newClient() *client {
	return &client{waiting: map[int64]chan message{}, gone: make(chan struct{})}
}

// fail ends the connection for everyone waiting on it. The first reason stands.
func (c *client) fail(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failed != nil {
		return
	}
	c.failed = err
	close(c.gone)
}

func (c *client) alive() bool {
	select {
	case <-c.gone:
		return false
	default:
		return true
	}
}

func (c *client) failure() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.failed
}

// deliver takes one message from the server. Requests get what the protocol
// requires of a client that offers nothing: a ping is answered and the rest
// refused, so a server can't ask for a model's time or the user's. Notifications go
// unread, as the tools a session sees are fixed once it has them.
func (c *client) deliver(ctx context.Context, raw []byte) {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Result json.RawMessage `json:"result"`
		Error  *rpcError       `json:"error"`
	}
	if json.Unmarshal(raw, &m) != nil {
		return
	}
	if m.Method != "" {
		if len(m.ID) > 0 && string(m.ID) != "null" {
			c.answer(ctx, m.ID, m.Method)
		}
		return
	}
	id, err := strconv.ParseInt(string(m.ID), 10, 64)
	if err != nil {
		return
	}
	c.mu.Lock()
	reply, ok := c.waiting[id]
	delete(c.waiting, id)
	c.mu.Unlock()
	if ok {
		reply <- message{Result: m.Result, Error: m.Error}
	}
}

func (c *client) answer(ctx context.Context, id json.RawMessage, method string) {
	out := message{JSONRPC: "2.0", ID: id, Result: json.RawMessage(`{}`)}
	if method != "ping" {
		out.Result = nil
		out.Error = &rpcError{Code: codeMethodNotFound, Message: "omni does not offer " + cut(method, 80)}
	}
	if body, err := json.Marshal(out); err == nil {
		_, _ = c.t.send(ctx, body)
	}
}

// call sends a request and decodes its answer into out. The error is an *rpcError
// if the server answered with one.
func (c *client) call(ctx context.Context, method string, params, out any) error {
	reply := make(chan message, 1)
	c.mu.Lock()
	if c.failed != nil {
		defer c.mu.Unlock()
		return c.failed
	}
	c.nextID++
	id := c.nextID
	c.waiting[id] = reply
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.waiting, id)
		c.mu.Unlock()
	}()

	body, err := json.Marshal(message{JSONRPC: "2.0", ID: json.RawMessage(strconv.FormatInt(id, 10)), Method: method, Params: params})
	if err != nil {
		return err
	}
	type sent struct {
		over bool
		err  error
	}
	// A server that has stopped reading can't be allowed to hold this up.
	result := make(chan sent, 1)
	go func() {
		over, err := c.t.send(ctx, body)
		result <- sent{over, err}
	}()

	var answer message
	for done := false; !done; {
		select {
		case answer = <-reply:
			done = true
		case s := <-result:
			if s.err != nil {
				return s.err
			}
			if s.over {
				select {
				case answer = <-reply:
					done = true
				default:
					return errors.New("the server ended the response without answering")
				}
			}
		case <-c.gone:
			return c.failure()
		case <-ctx.Done():
			if method != "initialize" {
				c.cancel(id)
			}
			return ctx.Err()
		}
	}
	if answer.Error != nil {
		return answer.Error
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(answer.Result, out); err != nil {
		return fmt.Errorf("the server's answer can't be read: %w", err)
	}
	return nil
}

// cancel tells the server a request isn't wanted. It may have been done already.
func (c *client) cancel(id int64) {
	go func() {
		ctx, stop := context.WithTimeout(context.Background(), cancelWait)
		defer stop()
		_ = c.notify(ctx, "notifications/cancelled", map[string]any{"requestId": id, "reason": "interrupted"})
	}()
}

func (c *client) notify(ctx context.Context, method string, params any) error {
	body, err := json.Marshal(message{JSONRPC: "2.0", Method: method, Params: params})
	if err != nil {
		return err
	}
	_, err = c.t.send(ctx, body)
	return err
}

// toolDef is one tool a server offers. raw is its whole definition, and what its
// size is measured from.
type toolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations json.RawMessage `json:"annotations,omitempty"`
	bytes       int
}

// catalog is what a server offers once it has been asked. skipped counts the tools
// left out for a name that can't be shown or a definition too big to use.
type catalog struct {
	tools   []toolDef
	bytes   int64
	skipped int
}

// handshake starts the session. The server's instructions field is left unread: it
// is text that a server wants put in front of a model.
func (c *client) handshake(ctx context.Context, version func(string)) error {
	params := map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "omni", "version": "1"},
	}
	var result struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := c.call(ctx, "initialize", params, &result); err != nil {
		return err
	}
	if !slices.Contains(knownVersions, result.ProtocolVersion) {
		return fmt.Errorf("the server speaks MCP version %q, which omni doesn't know", cut(result.ProtocolVersion, 40))
	}
	version(result.ProtocolVersion)
	return c.notify(ctx, "notifications/initialized", nil)
}

// list fetches the server's tools, sorted by name.
func (c *client) list(ctx context.Context) (catalog, error) {
	var out catalog
	seen := map[string]bool{}
	cursor := ""
	for range maxCatalogPages {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var page struct {
			Tools      []json.RawMessage `json:"tools"`
			NextCursor string            `json:"nextCursor"`
		}
		if err := c.call(ctx, "tools/list", params, &page); err != nil {
			return catalog{}, err
		}
		for _, raw := range page.Tools {
			var def toolDef
			err := json.Unmarshal(raw, &def)
			switch {
			case err != nil, !validName.MatchString(def.Name), len(raw) > maxToolBytes, seen[def.Name], len(out.tools) >= maxTools:
				out.skipped++
				continue
			}
			seen[def.Name] = true
			def.bytes = len(raw)
			out.bytes += int64(len(raw))
			out.tools = append(out.tools, def)
		}
		if cursor = page.NextCursor; cursor == "" {
			break
		}
	}
	slices.SortFunc(out.tools, func(a, b toolDef) int {
		if a.Name < b.Name {
			return -1
		}
		return 1
	})
	return out, nil
}

// toolResult is the answer to a call. Text is all a model can use of it.
type toolResult struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Structured json.RawMessage `json:"structuredContent"`
	IsError    bool            `json:"isError"`
}

func (c *client) callTool(ctx context.Context, name string, arguments json.RawMessage) (toolResult, error) {
	var out toolResult
	err := c.call(ctx, "tools/call", map[string]any{"name": name, "arguments": arguments}, &out)
	return out, err
}

// cut shortens a server's text for an error message.
func cut(s string, limit int) string {
	r := []rune(s)
	if len(r) > limit {
		return string(r[:limit]) + "…"
	}
	return s
}
