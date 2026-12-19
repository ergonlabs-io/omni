package headless

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// claude speaks Claude Code's stream-json: one JSON object a line each way. A person's
// message goes in as a "user" line, and the agent answers with "assistant" and "user"
// lines for its own messages and tool results, and a "result" line when the turn is
// over. Control requests go both ways: Run sends "interrupt", and the agent sends
// "can_use_tool" for the permission prompts --permission-prompt-tool=stdio sends here.
type claude struct {
	requests int
	// tools are the calls on the go, so a result can say which tool it was.
	tools map[string]event.ToolCall
}

type claudeLine struct {
	Type      string          `json:"type"`
	Subtype   string          `json:"subtype"`
	Message   *claudeMessage  `json:"message"`
	IsError   bool            `json:"is_error"`
	Result    string          `json:"result"`
	Errors    []string        `json:"errors"`
	RequestID string          `json:"request_id"`
	Request   json.RawMessage `json:"request"`
}

type claudeMessage struct {
	Content json.RawMessage `json:"content"`
}

type claudeBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

type claudeToolRequest struct {
	Subtype   string          `json:"subtype"`
	ToolName  string          `json:"tool_name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
}

// Claude Code reads nothing until it has a message, so it's ready as soon as it runs.
func (c *claude) begin(r *runner) error {
	c.tools = map[string]event.ToolCall{}
	r.ready()
	return nil
}

func (c *claude) send(r *runner, text string) error {
	return r.write(map[string]any{
		"type":               "user",
		"message":            map[string]any{"role": "user", "content": []map[string]string{{"type": "text", "text": text}}},
		"parent_tool_use_id": nil,
		"session_id":         "",
	})
}

func (c *claude) interrupt(r *runner) error {
	c.requests++
	return r.write(map[string]any{
		"type":       "control_request",
		"request_id": "omni-" + strconv.Itoa(c.requests),
		"request":    map[string]string{"subtype": "interrupt"},
	})
}

func (c *claude) line(r *runner, data []byte) {
	var l claudeLine
	if json.Unmarshal(data, &l) != nil {
		return // something that isn't the protocol, such as a warning
	}
	switch l.Type {
	case "assistant":
		if l.Message != nil {
			c.assistant(r, l.Message.Content)
		}
	case "user":
		if l.Message != nil {
			c.results(r, l.Message.Content)
		}
	case "result":
		c.tools = map[string]event.ToolCall{}
		if !l.IsError && l.Subtype == "success" {
			r.completeTurn()
			return
		}
		why := l.Result
		if why == "" && len(l.Errors) > 0 {
			why = l.Errors[0]
		}
		if why == "" {
			why = "the turn ended with " + l.Subtype
		}
		r.failTurn(why)
	case "control_request":
		c.control(r, l.RequestID, l.Request)
	}
}

func (c *claude) assistant(r *runner, content json.RawMessage) {
	var blocks []claudeBlock
	if json.Unmarshal(content, &blocks) != nil {
		var text string
		if json.Unmarshal(content, &text) == nil && text != "" {
			r.add(event.AssistantMessage{Content: []event.Part{{Type: event.PartText, Text: text}}})
		}
		return
	}
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if b.Text != "" {
				r.add(event.AssistantMessage{Content: []event.Part{{Type: event.PartText, Text: b.Text}}})
			}
		case "thinking":
			if b.Thinking != "" {
				r.add(event.Reasoning{Summary: b.Thinking})
			}
		case "tool_use":
			call := event.ToolCall{
				ToolCallID:  event.ToolCallID(b.ID),
				Tool:        b.Name,
				ToolKind:    claudeToolKind(b.Name),
				Title:       claudeTitle(b.Name, b.Input),
				Status:      event.ToolInProgress,
				RawInput:    nonEmpty(b.Input),
				StartedAtMs: time.Now().UnixMilli(),
			}
			c.tools[b.ID] = call
			r.addID(toolItem(b.ID), call)
		}
	}
}

func (c *claude) results(r *runner, content json.RawMessage) {
	var blocks []claudeBlock
	if json.Unmarshal(content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		if b.Type != "tool_result" {
			continue
		}
		call, ok := c.tools[b.ToolUseID]
		if !ok {
			call = event.ToolCall{ToolCallID: event.ToolCallID(b.ToolUseID), ToolKind: event.ToolKindOther, Title: "tool"}
		}
		delete(c.tools, b.ToolUseID)
		now := time.Now().UnixMilli()
		call.CompletedAtMs = &now
		call.Status = event.ToolCompleted
		if b.IsError {
			call.Status = event.ToolFailed
		}
		call.RawOutput = nonEmpty(b.Content)
		r.addID(toolItem(b.ToolUseID), call)
	}
}

// control answers the agent's control requests. A permission prompt goes to the log
// for a client to answer; anything else gets an error, so the agent isn't left
// waiting for an answer that never comes.
func (c *claude) control(r *runner, id string, raw json.RawMessage) {
	var req claudeToolRequest
	_ = json.Unmarshal(raw, &req)
	if req.Subtype != "can_use_tool" {
		_ = r.write(map[string]any{"type": "control_response", "response": map[string]any{
			"subtype": "error", "request_id": id, "error": "omni doesn't handle " + strconv.Quote(req.Subtype),
		}})
		return
	}
	if r.turn == "" {
		// Nothing a person could answer: the ID would carry no turn, and one the
		// agent repeats would read as already answered.
		_ = r.write(map[string]any{"type": "control_response", "response": map[string]any{
			"subtype": "success", "request_id": id,
			"response": map[string]any{"behavior": "deny", "message": "There is no turn in omni to ask about this."},
		}})
		return
	}
	input := req.Input
	if len(input) == 0 {
		input = json.RawMessage("{}")
	}
	// All of the call, not only its command: an argument the person isn't shown can
	// change what a yes does, as Bash's dangerouslyDisableSandbox does, and a file
	// tool's content is what it writes.
	var whole bytes.Buffer
	if json.Compact(&whole, input) != nil {
		whole.Reset()
		whole.Write(input)
	}
	subject := event.Subject{Type: "tool", Tool: req.ToolName, Command: whole.String(), Wrapped: true}
	// The turn is in the ID because the agent's request IDs are its own: one that
	// repeats must not read as already answered.
	r.ask(event.ApprovalID(fmt.Sprintf("claude:%s:%s", r.turn, id)), event.ApprovalRequest{
		ToolCallID: event.ToolCallID(req.ToolUseID),
		Subject:    subject,
		Title:      fmt.Sprintf("Claude Code asks to use %s", claudeTitle(req.ToolName, input)),
	}, func(allow bool) {
		response := map[string]any{"behavior": "deny", "message": "A person said no to this in omni."}
		if allow {
			response = map[string]any{"behavior": "allow", "updatedInput": input}
		}
		_ = r.write(map[string]any{"type": "control_response", "response": map[string]any{
			"subtype": "success", "request_id": id, "response": response,
		}})
	})
}

func toolItem(id string) event.ItemID { return event.ItemID("tool:" + id) }

func claudeToolKind(name string) event.ToolKind {
	switch name {
	case "Read", "NotebookRead":
		return event.ToolKindRead
	case "Edit", "MultiEdit", "Write", "NotebookEdit":
		return event.ToolKindEdit
	case "Grep", "Glob", "LS":
		return event.ToolKindSearch
	case "Bash", "BashOutput", "KillShell":
		return event.ToolKindExecute
	case "WebFetch", "WebSearch":
		return event.ToolKindFetch
	}
	return event.ToolKindOther
}

// claudeTitle is a tool call as a client shows it: the tool, and what it works on.
func claudeTitle(name string, input json.RawMessage) string {
	for _, key := range []string{"command", "file_path", "path", "pattern", "url", "query", "description"} {
		if v := field(input, key); v != "" {
			return name + ": " + event.Excerpt(v, 200)
		}
	}
	return name
}

// field is one string field of a JSON object, or "".
func field(raw json.RawMessage, key string) string {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	var s string
	if json.Unmarshal(m[key], &s) != nil {
		return ""
	}
	return s
}

func nonEmpty(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return raw
}
