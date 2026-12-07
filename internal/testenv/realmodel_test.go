//go:build realagent && unix

package testenv

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

// toolCall is one step of a script: the tool the model calls, and its input.
type toolCall struct {
	Name  string
	Input map[string]any
}

// step makes a script's next call when the model is asked for it, so that a call can
// name what only exists by then, such as a session's writer socket.
type step func() toolCall

// scriptedModel is the loopback model a real agent talks to. It speaks the Anthropic
// Messages API (Claude Code) and the OpenAI Responses API (Codex), streamed or not.
// It keeps no state between requests: which step comes next is how many tool calls
// the request's own history already has, so a retried request gets the same answer.
// A request that offers no shell tool, such as one for a title, gets a line of text.
//
// Everything that reaches it is logged, and every tool result an agent sends back is
// kept by its call's id, which is how the harness reads what each step did.
type scriptedModel struct {
	t      testing.TB
	srv    *httptest.Server
	script []step
	log    *os.File

	mu      sync.Mutex
	results map[string]string // tool call id → what the agent sent back
	tools   [][]string        // the tool names each main request offered
	calls   int
	made    map[string]toolCall // tool call id → the call, as it was made
}

func newScriptedModel(t testing.TB, logPath string, script []step) *scriptedModel {
	t.Helper()
	f, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	m := &scriptedModel{t: t, script: script, log: f, results: map[string]string{}, made: map[string]toolCall{}}
	m.srv = httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(func() { m.srv.Close(); f.Close() })
	return m
}

func (m *scriptedModel) URL() string { return m.srv.URL }

func (m *scriptedModel) record(r *http.Request, body []byte, note string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	entry := map[string]any{"method": r.Method, "host": r.Host, "path": r.URL.Path, "note": note, "bytes": len(body),
		"remote": r.RemoteAddr, "ua": r.Header.Get("User-Agent")}
	if json.Valid(body) {
		// Only fake keys travel, and in headers, which aren't kept.
		entry["body"] = json.RawMessage(body)
	}
	line, _ := json.Marshal(entry)
	m.log.Write(append(line, '\n'))
}

func (m *scriptedModel) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/messages"):
		m.anthropic(w, r, body)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/responses"):
		m.responses(w, r, body)
	default:
		m.record(r, body, "not served")
		http.NotFound(w, r)
	}
}

// result is the agent's answer to one call, "" before it has sent one.
func (m *scriptedModel) result(id string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.results[id]
}

// Made is the call with that id, as the model made it.
func (m *scriptedModel) Made(id string) (toolCall, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.made[id]
	return c, ok
}

// Tools is the tool names the first main request offered.
func (m *scriptedModel) Tools() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.tools) == 0 {
		return nil
	}
	return m.tools[0]
}

func (m *scriptedModel) next(n int, id string) (toolCall, bool) {
	if n >= len(m.script) {
		return toolCall{}, false
	}
	c := m.script[n]()
	m.mu.Lock()
	m.made[id] = c
	m.mu.Unlock()
	return c, true
}

// text is what a content field holds, a string or a list of blocks, as text.
func text(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		var b strings.Builder
		for _, x := range blocks {
			b.WriteString(x.Text)
		}
		return b.String()
	}
	return string(raw)
}

// --- Anthropic Messages ---

func (m *scriptedModel) anthropic(w http.ResponseWriter, r *http.Request, body []byte) {
	var req struct {
		Stream   bool `json:"stream"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		m.record(r, body, "bad json")
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	var names []string
	main := false
	for _, t := range req.Tools {
		names = append(names, t.Name)
		main = main || t.Name == "Bash"
	}
	done := 0
	for _, msg := range req.Messages {
		var blocks []struct {
			Type      string          `json:"type"`
			ID        string          `json:"id"`
			ToolUseID string          `json:"tool_use_id"`
			Content   json.RawMessage `json:"content"`
			IsError   bool            `json:"is_error"`
		}
		if json.Unmarshal(msg.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			switch {
			case msg.Role == "assistant" && b.Type == "tool_use" && strings.HasPrefix(b.ID, "toolu_harness_"):
				done++
			case msg.Role == "user" && b.Type == "tool_result":
				out := text(b.Content)
				if b.IsError {
					out = "ERROR: " + out
				}
				m.mu.Lock()
				m.results[b.ToolUseID] = out
				m.mu.Unlock()
			}
		}
	}
	var call toolCall
	var ok bool
	id := fmt.Sprintf("toolu_harness_%d", done)
	if main {
		m.mu.Lock()
		m.tools = append(m.tools, names)
		m.mu.Unlock()
		call, ok = m.next(done, id)
	}
	note := fmt.Sprintf("anthropic main=%v step=%d", main, done)
	if ok {
		note += " call=" + call.Name
	}
	m.record(r, body, note)

	if !req.Stream {
		content := []any{map[string]any{"type": "text", "text": "done"}}
		stop := "end_turn"
		if ok {
			content = []any{map[string]any{"type": "tool_use", "id": id, "name": call.Name, "input": call.Input}}
			stop = "tool_use"
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"id": "msg_" + id, "type": "message", "role": "assistant", "model": "claude-harness-scripted",
			"content": content, "stop_reason": stop, "stop_sequence": nil, "usage": map[string]int{"input_tokens": 1, "output_tokens": 1}})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(event string, data any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
	}
	send("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_" + id, "type": "message", "role": "assistant",
		"model": "claude-harness-scripted", "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": 1, "output_tokens": 1}}})
	stop := "end_turn"
	if ok {
		input, _ := json.Marshal(call.Input)
		send("content_block_start", map[string]any{"type": "content_block_start", "index": 0,
			"content_block": map[string]any{"type": "tool_use", "id": id, "name": call.Name, "input": map[string]any{}}})
		send("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": string(input)}})
		stop = "tool_use"
	} else {
		send("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		send("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "done"}})
	}
	send("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	send("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop, "stop_sequence": nil},
		"usage": map[string]int{"output_tokens": 1}})
	send("message_stop", map[string]any{"type": "message_stop"})
}

// --- OpenAI Responses ---

// codexShell is how a command goes to whichever shell tool Codex offers.
func codexShell(tools []string, command string) (string, map[string]any) {
	for _, t := range tools {
		switch t {
		case "exec_command":
			return t, map[string]any{"cmd": command}
		case "shell_command":
			return t, map[string]any{"command": command}
		}
	}
	return "shell", map[string]any{"command": []string{"bash", "-lc", command}}
}

func (m *scriptedModel) responses(w http.ResponseWriter, r *http.Request, body []byte) {
	var req struct {
		Input []json.RawMessage `json:"input"`
		Tools []struct {
			Type string `json:"type"`
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		m.record(r, body, "bad json")
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	var names []string
	main := false
	for _, t := range req.Tools {
		name := t.Name
		if name == "" {
			name = t.Type
		}
		names = append(names, name)
		main = main || strings.Contains(name, "shell") || name == "exec_command"
	}
	done := 0
	for _, raw := range req.Input {
		var item struct {
			Type   string          `json:"type"`
			CallID string          `json:"call_id"`
			Output json.RawMessage `json:"output"`
		}
		if json.Unmarshal(raw, &item) != nil {
			continue
		}
		switch item.Type {
		case "function_call", "custom_tool_call", "local_shell_call":
			if strings.HasPrefix(item.CallID, "call_harness_") {
				done++
			}
		case "function_call_output", "custom_tool_call_output":
			out := text(item.Output)
			var wrapped struct {
				Content string `json:"content"`
			}
			if json.Unmarshal([]byte(out), &wrapped) == nil && wrapped.Content != "" {
				out = wrapped.Content
			}
			m.mu.Lock()
			m.results[item.CallID] = out
			m.mu.Unlock()
		}
	}
	id := fmt.Sprintf("call_harness_%d", done)
	var call toolCall
	var ok bool
	if main {
		m.mu.Lock()
		m.tools = append(m.tools, names)
		m.mu.Unlock()
		call, ok = m.next(done, id)
	}
	var item map[string]any
	note := fmt.Sprintf("responses main=%v step=%d", main, done)
	if ok {
		name, args := call.Name, call.Input
		if name == "shell" {
			name, args = codexShell(names, call.Input["command"].(string))
		}
		a, _ := json.Marshal(args)
		item = map[string]any{"type": "function_call", "id": "fc_" + id, "call_id": id, "name": name, "arguments": string(a), "status": "completed"}
		note += " call=" + name
	} else {
		item = map[string]any{"type": "message", "id": "msg_" + id, "role": "assistant", "status": "completed",
			"content": []any{map[string]any{"type": "output_text", "text": "done", "annotations": []any{}}}}
	}
	m.record(r, body, note)
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(data map[string]any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", data["type"], b)
	}
	resp := map[string]any{"id": "resp_" + id, "object": "response", "status": "in_progress", "output": []any{}}
	send(map[string]any{"type": "response.created", "response": resp})
	send(map[string]any{"type": "response.output_item.added", "output_index": 0, "item": item})
	send(map[string]any{"type": "response.output_item.done", "output_index": 0, "item": item})
	send(map[string]any{"type": "response.completed", "response": map[string]any{"id": "resp_" + id, "object": "response", "status": "completed",
		"output": []any{item},
		"usage": map[string]any{"input_tokens": 1, "input_tokens_details": map[string]int{"cached_tokens": 0}, "output_tokens": 1,
			"output_tokens_details": map[string]int{"reasoning_tokens": 0}, "total_tokens": 2}}})
}

// --- the trap ---

// trapProxy is what HTTPS_PROXY and HTTP_PROXY point at in a real run, so that
// anything trying to leave the machine is logged and refused instead of sent. NO_PROXY
// keeps loopback off it. A program that ignores the proxy variables isn't caught here;
// the harness says so.
type trapProxy struct {
	ln  net.Listener
	mu  sync.Mutex
	got []string
}

func newTrapProxy(t testing.TB) *trapProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &trapProxy{ln: ln}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go p.handle(c)
		}
	}()
	return p
}

func (p *trapProxy) URL() string { return "http://" + p.ln.Addr().String() }

func (p *trapProxy) handle(c net.Conn) {
	defer c.Close()
	req, err := http.ReadRequest(bufio.NewReader(c))
	if err != nil {
		return
	}
	p.mu.Lock()
	p.got = append(p.got, req.Method+" "+req.Host+req.URL.Path)
	p.mu.Unlock()
	io.WriteString(c, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
}

// Got is every request the trap refused.
func (p *trapProxy) Got() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.got...)
}
